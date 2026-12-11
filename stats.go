package main

import (
	"bytes"
	"container/heap"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// DayStat holds the commit count for a single calendar day.
type DayStat struct {
	Date  time.Time
	Count int
}

// CommitInfo holds metadata for a single commit.
type CommitInfo struct {
	Hash    string
	Author  string
	Email   string
	Date    time.Time
	Hour    int
	Weekday time.Weekday
	Month   time.Month
	Message string
	Files   []string // populated only by WithCommitFiles or WithCommitLineStats

	// Lines added and deleted, populated only by WithCommitLineStats.
	Additions int
	Deletions int
}

// commitQueue is a heap of commits ordered newest first by committer time.
// Commits with the same time come out in the order they went in.
type commitQueue []queuedCommit

type queuedCommit struct {
	commit *object.Commit
	seq    int
}

func (q commitQueue) Len() int      { return len(q) }
func (q commitQueue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q commitQueue) Less(i, j int) bool {
	a, b := q[i].commit.Committer.When, q[j].commit.Committer.When
	if !a.Equal(b) {
		return a.After(b)
	}
	return q[i].seq < q[j].seq
}
func (q *commitQueue) Push(x any) { *q = append(*q, x.(queuedCommit)) }
func (q *commitQueue) Pop() any {
	old := *q
	x := old[len(old)-1]
	*q = old[:len(old)-1]
	return x
}

// CollectCommits walks the entire commit log reachable from HEAD and
// returns per-commit metadata, newest first by committer time, as `git log`
// orders it. Parents that are missing, as in a shallow clone, are skipped.
// Files is left empty; see WithCommitFiles.
func CollectCommits(repo *git.Repository, mm *Mailmap) ([]CommitInfo, error) {
	ref, err := repo.Head()
	if err != nil {
		return nil, err
	}
	head, err := repo.CommitObject(ref.Hash())
	if err != nil {
		return nil, err
	}

	queue := &commitQueue{{commit: head}}
	queued := map[plumbing.Hash]bool{head.Hash: true}
	seq := 0

	var commits []CommitInfo
	for queue.Len() > 0 {
		c := heap.Pop(queue).(queuedCommit).commit

		for _, h := range c.ParentHashes {
			if queued[h] {
				continue
			}
			queued[h] = true
			parent, err := repo.CommitObject(h)
			if errors.Is(err, plumbing.ErrObjectNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			seq++
			heap.Push(queue, queuedCommit{commit: parent, seq: seq})
		}

		when := c.Author.When
		name, email := mm.Resolve(c.Author.Name, c.Author.Email)
		ci := CommitInfo{
			Hash:    c.Hash.String(),
			Author:  name,
			Email:   email,
			Date:    truncateToDay(when),
			Hour:    when.Hour(),
			Weekday: when.Weekday(),
			Month:   when.Month(),
			Message: strings.TrimSpace(c.Message),
		}
		commits = append(commits, ci)
	}

	return commits, nil
}

// WithCommitFiles returns a copy of commits with each commit's changed file
// paths filled in. This is much slower than collecting the commits. The input
// is not modified.
func WithCommitFiles(repo *git.Repository, commits []CommitInfo) ([]CommitInfo, error) {
	result := make([]CommitInfo, len(commits))
	copy(result, commits)
	for i := range result {
		c, err := repo.CommitObject(plumbing.NewHash(result[i].Hash))
		if err != nil {
			return nil, err
		}
		result[i].Files = commitFiles(c)
	}
	return result, nil
}

// WithCommitLineStats returns a copy of commits with each commit's changed
// file paths and its added and deleted line counts filled in. It diffs file
// contents, so it is slower still than WithCommitFiles. The input is not
// modified.
func WithCommitLineStats(repo *git.Repository, commits []CommitInfo) ([]CommitInfo, error) {
	result := make([]CommitInfo, len(commits))
	copy(result, commits)
	for i := range result {
		c, err := repo.CommitObject(plumbing.NewHash(result[i].Hash))
		if err != nil {
			return nil, err
		}
		result[i].Files = commitFiles(c)
		result[i].Additions, result[i].Deletions = commitLineStats(c)
	}
	return result, nil
}

// commitLineStats returns the number of lines a commit adds and deletes, as
// `git log --numstat` counts them: binary files count no lines, renames count
// only their edits, and merge commits count nothing.
func commitLineStats(c *object.Commit) (additions, deletions int) {
	if c.NumParents() > 1 {
		return 0, 0
	}

	tree, err := c.Tree()
	if err != nil {
		return 0, 0
	}

	parentTree := &object.Tree{} // a root commit adds every line
	if c.NumParents() > 0 {
		parent, err := c.Parents().Next()
		if err != nil {
			return 0, 0
		}
		if parentTree, err = parent.Tree(); err != nil {
			return 0, 0
		}
	}

	patch, err := parentTree.PatchContext(context.Background(), tree)
	if err != nil {
		return 0, 0
	}
	for _, fs := range patch.Stats() {
		additions += fs.Addition
		deletions += fs.Deletion
	}
	return additions, deletions
}

// commitFiles returns the list of file paths changed by a commit. Merge
// commits report no files, as in `git log --stat`: their changes belong to the
// commits being merged.
func commitFiles(c *object.Commit) []string {
	if c.NumParents() > 1 {
		return nil
	}

	tree, err := c.Tree()
	if err != nil {
		return nil
	}

	var parentTree *object.Tree
	if c.NumParents() > 0 {
		parent, err := c.Parents().Next()
		if err == nil {
			parentTree, _ = parent.Tree()
		}
	}

	if parentTree == nil {
		// Root commit — list all files.
		var files []string
		tree.Files().ForEach(func(f *object.File) error {
			files = append(files, f.Name)
			return nil
		})
		return files
	}

	// Rename detection is off: both sides of a rename are recorded below
	// anyway, and detecting them means reading blob contents.
	changes, err := object.DiffTreeWithOptions(context.Background(), parentTree, tree,
		&object.DiffTreeOptions{DetectRenames: false})
	if err != nil {
		return nil
	}

	var files []string
	for _, ch := range changes {
		if ch.From.Name != "" {
			files = append(files, ch.From.Name)
		}
		if ch.To.Name != "" && ch.To.Name != ch.From.Name {
			files = append(files, ch.To.Name)
		}
	}
	return files
}

// CommitsToDailyStats aggregates commits into daily counts.
func CommitsToDailyStats(commits []CommitInfo) []DayStat {
	if len(commits) == 0 {
		return nil
	}

	// Commits dated after today count as today. Dates are the author's local
	// date, so a commit made moments ago in a timezone ahead of ours can be
	// dated tomorrow; clocks set wrong can be years ahead.
	now := truncateToDay(time.Now())
	counts := make(map[time.Time]int)
	var earliest time.Time
	for _, c := range commits {
		d := c.Date
		if d.After(now) {
			d = now
		}
		counts[d]++
		if earliest.IsZero() || d.Before(earliest) {
			earliest = d
		}
	}

	var stats []DayStat
	for d := earliest; !d.After(now); d = d.AddDate(0, 0, 1) {
		stats = append(stats, DayStat{Date: d, Count: counts[d]})
	}
	return stats
}

// FilterCommits returns only commits matching the given filter expression.
func FilterCommits(commits []CommitInfo, expr FilterExpr) []CommitInfo {
	if expr == nil {
		return commits
	}
	var result []CommitInfo
	for i := range commits {
		if expr.Match(&commits[i]) {
			result = append(result, commits[i])
		}
	}
	return result
}

// Granularity represents the time bucket size for chart aggregation.
type Granularity int

const (
	GranularityDaily Granularity = iota
	GranularityWeekly
	GranularityMonthly
	GranularityYearly
)

func (g Granularity) String() string {
	switch g {
	case GranularityWeekly:
		return "weekly"
	case GranularityMonthly:
		return "monthly"
	case GranularityYearly:
		return "yearly"
	default:
		return "daily"
	}
}

func (g Granularity) Next() Granularity {
	return (g + 1) % 4
}

// AggregateStats buckets daily stats into the given granularity.
func AggregateStats(daily []DayStat, g Granularity) []DayStat {
	if g == GranularityDaily || len(daily) == 0 {
		return daily
	}

	buckets := make(map[time.Time]int)
	var keys []time.Time

	for _, s := range daily {
		key := bucketKey(s.Date, g)
		if _, exists := buckets[key]; !exists {
			keys = append(keys, key)
		}
		buckets[key] += s.Count
	}

	sort.Slice(keys, func(i, j int) bool { return keys[i].Before(keys[j]) })

	result := make([]DayStat, len(keys))
	for i, k := range keys {
		result[i] = DayStat{Date: k, Count: buckets[k]}
	}
	return result
}

func bucketKey(t time.Time, g Granularity) time.Time {
	switch g {
	case GranularityWeekly:
		weekday := int(t.Weekday())
		if weekday == 0 {
			weekday = 7
		}
		monday := t.AddDate(0, 0, -(weekday - 1))
		return time.Date(monday.Year(), monday.Month(), monday.Day(), 0, 0, 0, 0, time.UTC)
	case GranularityMonthly:
		return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
	case GranularityYearly:
		return time.Date(t.Year(), 1, 1, 0, 0, 0, 0, time.UTC)
	default:
		return t
	}
}

func truncateToDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// FileHealthInfo holds code health signals for a single file.
type FileHealthInfo struct {
	Path        string
	Lines       int
	AuthorCount int
	LastChanged time.Time
	Churn       int // number of commits that touched this file
}

// binarySniffLen is how much of a file is checked for NUL bytes to decide
// whether it is binary. Git uses the same limit.
const binarySniffLen = 8000

// CollectFileLineCounts walks the HEAD tree and returns line counts per file.
// Binary files and files over 1 MB are left out.
func CollectFileLineCounts(repo *git.Repository) (map[string]int, error) {
	ref, err := repo.Head()
	if err != nil {
		return nil, err
	}
	commit, err := repo.CommitObject(ref.Hash())
	if err != nil {
		return nil, err
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, err
	}

	lineCounts := map[string]int{}
	err = tree.Files().ForEach(func(f *object.File) error {
		if f.Size > 1<<20 { // skip files >1MB
			return nil
		}
		reader, err := f.Reader()
		if err != nil {
			return nil
		}
		defer reader.Close()
		content, err := io.ReadAll(reader)
		if err != nil {
			return nil
		}
		if bytes.IndexByte(content[:min(len(content), binarySniffLen)], 0) >= 0 {
			return nil // binary
		}
		lines := bytes.Count(content, []byte("\n"))
		if len(content) > 0 && content[len(content)-1] != '\n' {
			lines++ // count last line without trailing newline
		}
		lineCounts[f.Name] = lines
		return nil
	})
	if err != nil {
		return nil, err
	}

	return lineCounts, nil
}

// BuildHealthData combines line counts with commit-derived author/staleness data.
// If filtered is true, only files that appear in commits are included.
func BuildHealthData(lineCounts map[string]int, commits []CommitInfo, filtered bool) []FileHealthInfo {
	authors := map[string]map[string]bool{}
	lastChanged := map[string]time.Time{}
	churn := map[string]int{}
	for i := range commits {
		c := &commits[i]
		for _, f := range c.Files {
			if authors[f] == nil {
				authors[f] = map[string]bool{}
			}
			authors[f][c.Author] = true
			churn[f]++
			if c.Date.After(lastChanged[f]) {
				lastChanged[f] = c.Date
			}
		}
	}

	var result []FileHealthInfo
	if filtered {
		// Only include files that appear in the (filtered) commits.
		seen := map[string]bool{}
		for path := range authors {
			if seen[path] {
				continue
			}
			seen[path] = true
			result = append(result, FileHealthInfo{
				Path:        path,
				Lines:       lineCounts[path],
				AuthorCount: len(authors[path]),
				LastChanged: lastChanged[path],
				Churn:       churn[path],
			})
		}
	} else {
		for path, lines := range lineCounts {
			result = append(result, FileHealthInfo{
				Path:        path,
				Lines:       lines,
				AuthorCount: len(authors[path]),
				LastChanged: lastChanged[path],
				Churn:       churn[path],
			})
		}
	}
	return result
}

// BranchInfo holds metadata for a single branch.
type BranchInfo struct {
	Name       string
	IsCurrent  bool
	LastCommit time.Time
	Author     string
	Ahead      int // commits ahead of HEAD
	Behind     int // commits behind HEAD
	Stale      bool   // true if last commit is older than 90 days
	RemoteGone bool   // true if upstream remote branch no longer exists
	HasRemote  bool   // true if branch tracks a remote branch
}

// CollectBranches enumerates local branches and computes ahead/behind vs HEAD.
func CollectBranches(repo *git.Repository, mm *Mailmap) ([]BranchInfo, error) {
	headRef, err := repo.Head()
	if err != nil {
		return nil, err
	}
	headGraph := loadCommitGraph(repo, headRef.Hash())

	// Build a set of remote-tracking branch refs for quick lookup.
	remoteRefs := map[string]bool{}
	refs, err := repo.References()
	if err == nil {
		refs.ForEach(func(ref *plumbing.Reference) error {
			if ref.Name().IsRemote() {
				remoteRefs[ref.Name().String()] = true
			}
			return nil
		})
	}

	cfg, _ := repo.Config()
	now := time.Now()

	branches, err := repo.Branches()
	if err != nil {
		return nil, err
	}

	var result []BranchInfo
	err = branches.ForEach(func(ref *plumbing.Reference) error {
		name := ref.Name().Short()
		commit, err := repo.CommitObject(ref.Hash())
		if err != nil {
			return nil
		}

		authorName, _ := mm.Resolve(commit.Author.Name, commit.Author.Email)
		bi := BranchInfo{
			Name:       name,
			IsCurrent:  headRef.Name().IsBranch() && headRef.Name().Short() == name,
			LastCommit: commit.Author.When,
			Author:     authorName,
			Stale:      now.Sub(commit.Author.When) > 90*24*time.Hour,
		}

		if ref.Hash() != headRef.Hash() {
			bi.Ahead, bi.Behind = aheadBehind(repo, headGraph, ref.Hash())
		}

		// Check remote tracking status.
		if cfg != nil {
			if brCfg, ok := cfg.Branches[name]; ok {
				bi.HasRemote = true
				remoteRef := fmt.Sprintf("refs/remotes/%s/%s", brCfg.Remote, brCfg.Name)
				if brCfg.Name == "" {
					remoteRef = fmt.Sprintf("refs/remotes/%s/%s", brCfg.Remote, name)
				}
				if !remoteRefs[remoteRef] {
					bi.RemoteGone = true
				}
			}
		}

		result = append(result, bi)
		return nil
	})
	if err != nil {
		return nil, err
	}

	return result, nil
}

// commitGraph maps each commit reachable from some starting point to its
// parents.
type commitGraph map[plumbing.Hash][]plumbing.Hash

// loadCommitGraph walks every commit reachable from the given hash. Commits
// that cannot be read, such as those cut off by a shallow clone, are left out.
func loadCommitGraph(repo *git.Repository, from plumbing.Hash) commitGraph {
	g := commitGraph{}
	seen := map[plumbing.Hash]bool{}
	stack := []plumbing.Hash{from}
	for len(stack) > 0 {
		h := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[h] {
			continue
		}
		seen[h] = true
		c, err := repo.CommitObject(h)
		if err != nil {
			continue
		}
		g[h] = c.ParentHashes
		stack = append(stack, c.ParentHashes...)
	}
	return g
}

// countReachable returns how many commits in the graph are reachable from the
// given hashes, the hashes themselves included.
func (g commitGraph) countReachable(from []plumbing.Hash) int {
	seen := map[plumbing.Hash]bool{}
	stack := append([]plumbing.Hash(nil), from...)
	for len(stack) > 0 {
		h := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		parents, ok := g[h]
		if !ok || seen[h] {
			continue
		}
		seen[h] = true
		stack = append(stack, parents...)
	}
	return len(seen)
}

// aheadBehind counts the commits reachable from branch but not from base
// (ahead), and those reachable from base but not from branch (behind). Only
// the commits base does not already have are read from the repository.
func aheadBehind(repo *git.Repository, base commitGraph, branch plumbing.Hash) (ahead, behind int) {
	var shared []plumbing.Hash // where the walk from branch meets base
	seen := map[plumbing.Hash]bool{}
	stack := []plumbing.Hash{branch}
	for len(stack) > 0 {
		h := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[h] {
			continue
		}
		seen[h] = true
		if _, ok := base[h]; ok {
			shared = append(shared, h)
			continue
		}
		c, err := repo.CommitObject(h)
		if err != nil {
			continue
		}
		ahead++
		stack = append(stack, c.ParentHashes...)
	}
	return ahead, len(base) - base.countReachable(shared)
}

// TagInfo holds metadata for a single tag/release.
type TagInfo struct {
	Name       string
	Date       time.Time // tagger date for annotated, commit date for lightweight
	CommitHash string
	Annotated  bool
	Message    string // tag message (annotated only)
}

// CollectTags enumerates all tags and returns them sorted newest first.
func CollectTags(repo *git.Repository) ([]TagInfo, error) {
	iter, err := repo.Tags()
	if err != nil {
		return nil, err
	}

	var tags []TagInfo
	err = iter.ForEach(func(ref *plumbing.Reference) error {
		name := ref.Name().Short()

		// Try annotated tag first.
		tagObj, err := repo.TagObject(ref.Hash())
		if err == nil {
			commit, cerr := tagObj.Commit()
			commitHash := ""
			if cerr == nil {
				commitHash = commit.Hash.String()
			}
			tags = append(tags, TagInfo{
				Name:       name,
				Date:       tagObj.Tagger.When,
				CommitHash: commitHash,
				Annotated:  true,
				Message:    strings.TrimSpace(tagObj.Message),
			})
			return nil
		}

		// Lightweight tag — resolve to commit.
		commit, err := repo.CommitObject(ref.Hash())
		if err != nil {
			return nil
		}
		tags = append(tags, TagInfo{
			Name:       name,
			Date:       commit.Author.When,
			CommitHash: commit.Hash.String(),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(tags, func(i, j int) bool {
		return tags[i].Date.After(tags[j].Date)
	})
	return tags, nil
}

// CommitsSinceLatestTag finds the newest tag reachable from HEAD and counts
// the commits HEAD has on top of it. tags must be sorted newest first, as
// CollectTags returns them. The name is empty if no tag is reachable.
func CommitsSinceLatestTag(repo *git.Repository, tags []TagInfo) (name string, count int) {
	ref, err := repo.Head()
	if err != nil {
		return "", 0
	}
	head := loadCommitGraph(repo, ref.Hash())

	for _, t := range tags {
		h := plumbing.NewHash(t.CommitHash)
		if _, ok := head[h]; !ok {
			continue
		}
		return t.Name, len(head) - head.countReachable([]plumbing.Hash{h})
	}
	return "", 0
}
