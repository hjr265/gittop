package main

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/go-git/go-git/v5"
	"github.com/muesli/termenv"
)

const (
	chromeTopHeight    = 2 // top bar + tab bar
	chromeBottomHeight = 1 // keybinding bar or filter input
	tabBarRow          = 1 // screen row of the tab bar

	optionCount       = 4  // rows in the options menu
	optionsInnerWidth = 36 // width of the options menu inside its border
)

type model struct {
	repo     *git.Repository
	repoPath string
	width    int
	height   int
	err      error
	loading  bool

	activeTab int
	pages     []Page

	branch  string
	shallow bool
	mailmap *Mailmap

	// Commit data.
	commits         []CommitInfo // all commits (without files)
	commitsWithFiles []CommitInfo // all commits (with files, lazily populated)
	stats           []DayStat   // unfiltered daily stats

	// scan counts manual refreshes. File and line stat scans report the value
	// they started with, so results from before a refresh can be dropped.
	scan int

	// Filter state.
	filterInput   textinput.Model
	filterActive  bool // true when typing in filter input
	filterQuery   string
	filterExpr    FilterExpr
	filterErr     error
	filteredStats []DayStat
	filtering     bool // true while re-scanning with files

	// Global date range.
	rangeIdx int

	// config is the config as loaded, so saving keeps settings the options
	// menu does not manage.
	config Config

	// Branch data.
	branchesLoaded  bool
	branchesLoading bool

	// Tag/release data.
	tags        []TagInfo
	commitsSince int // commits since latest tag (unfiltered)
	sinceTag    string // tag commitsSince is counted from
	tagsLoaded  bool
	tagsLoading bool

	// Health data.
	healthLoaded  bool
	healthLoading bool

	// Line stats (lines added and deleted per commit), loaded only when the
	// Contributors tab ranks by lines. Once loaded, commitsWithFiles holds them.
	lineStatsLoaded  bool
	lineStatsLoading bool

	// Options menu.
	optionsOpen   bool
	optionsCursor int
	theme         Theme
	truecolor     bool
	graphSymbol   GraphSymbol
	mouse       bool
}

type commitsMsg struct {
	commits []CommitInfo
	branch  string
	shallow bool
	err     error
	mailmap *Mailmap
}

// commitsWithFilesMsg is sent when a re-scan with file info completes.
type commitsWithFilesMsg struct {
	scan    int
	commits []CommitInfo
	err     error
}

// commitsWithLinesMsg is sent when a re-scan with file and line stats completes.
type commitsWithLinesMsg struct {
	scan    int
	commits []CommitInfo
	err     error
}

// needLineStatsMsg asks the model to load line stats, if it has not yet.
type needLineStatsMsg struct{}

type statsMsg struct {
	stats []DayStat
}

type tagsDataMsg struct {
	tags          []TagInfo
	commitsSince  int // commits since latest tag
	sinceTag      string // tag commitsSince is counted from
	err           error
}

type commitsDataMsg struct {
	commits  []CommitInfo
	filtered bool // true when a filter is active
	shallow  bool
	lines    bool // true when commits carry line stats
}

// newModel returns the model for repo. rangeLabel, if not empty, overrides
// the config's default_range.
func newModel(repo *git.Repository, path, rangeLabel string) model {
	ti := textinput.New()
	ti.Placeholder = `author:"name" and ("fix" or "bug") and path:*.go and branch:main`
	ti.CharLimit = 256
	ti.Width = 80

	cfg := LoadConfig()
	rangeIdx := defaultRangeIdx
	for _, label := range []string{cfg.DefaultRange, rangeLabel} {
		if i, ok := rangeIndex(label); ok {
			rangeIdx = i
		}
	}
	theme := ResolveTheme(cfg)
	ApplyTheme(theme)
	if cfg.Truecolor {
		lipgloss.SetColorProfile(termenv.TrueColor)
	} else {
		lipgloss.SetColorProfile(termenv.ANSI256)
	}
	m := model{
		repo:        repo,
		repoPath:    path,
		loading:     true,
		activeTab:   TabSummary,
		rangeIdx:    rangeIdx,
		config:      cfg,
		filterInput: ti,
		theme:       theme,
		truecolor:   cfg.Truecolor,
		graphSymbol: cfg.GraphSymbolValue(),
		mouse:       cfg.Mouse,
	}
	m.pages = []Page{
		newSummaryPage(),
		newActivityPage(),
		newContributorsPage(),
		newBranchesPage(),
		newHealthPage(),
		newReleasesPage(),
		newCommitsPage(repo),
	}
	if m.graphSymbol != GraphBraille {
		msg := graphSymbolMsg{symbol: m.graphSymbol}
		for i, p := range m.pages {
			m.pages[i], _ = p.Update(msg)
		}
	}
	return m
}

func (m model) Init() tea.Cmd {
	return loadCommits(m.repo)
}

// loadCommits returns a command that scans the repository: the mailmap, the
// commits reachable from HEAD, the current branch, and whether the clone is
// shallow. It reports them in a commitsMsg.
func loadCommits(repo *git.Repository) tea.Cmd {
	return func() tea.Msg {
		mm := LoadMailmap(repo)
		walkRepo, done := openExclusive(repo)
		commits, err := CollectCommits(walkRepo, mm)
		done()
		branch := ""
		if ref, e := repo.Head(); e == nil {
			if ref.Name().IsBranch() {
				branch = ref.Name().Short()
			} else {
				branch = ref.Hash().String()[:8]
			}
		}
		shallow := false
		if hashes, serr := repo.Storer.Shallow(); serr == nil && len(hashes) > 0 {
			shallow = true
		}
		return commitsMsg{commits: commits, branch: branch, shallow: shallow, err: err, mailmap: mm}
	}
}

// pageCapturesKeys reports whether the active page is in a mode that takes
// every key press: a text input, or a sub-view with its own keys.
func (m model) pageCapturesKeys() bool {
	switch p := m.pages[m.activeTab].(type) {
	case *commitsPage:
		return p.showDiff || p.searching
	case *healthPage:
		return p.editing
	}
	return false
}

// loadCommitFiles returns a command that adds file lists to the loaded
// commits and reports them in a commitsWithFilesMsg.
func (m model) loadCommitFiles() tea.Cmd {
	repo, mm, commits, scan := m.repo, m.mailmap, m.commits, m.scan
	return func() tea.Msg {
		repo, done := openExclusive(repo)
		defer done()
		if commits == nil {
			// The first scan has not finished yet, so walk the history here.
			if mm == nil {
				mm = LoadMailmap(repo)
			}
			var err error
			commits, err = CollectCommits(repo, mm)
			if err != nil {
				return commitsWithFilesMsg{scan: scan, err: err}
			}
		}
		withFiles, err := WithCommitFiles(repo, commits)
		return commitsWithFilesMsg{scan: scan, commits: withFiles, err: err}
	}
}

// loadCommitLineStats returns a command that adds file lists and line stats
// to the loaded commits and reports them in a commitsWithLinesMsg.
func (m model) loadCommitLineStats() tea.Cmd {
	repo, commits, scan := m.repo, m.commits, m.scan
	return func() tea.Msg {
		repo, done := openExclusive(repo)
		defer done()
		withLines, err := WithCommitLineStats(repo, commits)
		return commitsWithLinesMsg{scan: scan, commits: withLines, err: err}
	}
}

// maybeLoadLineStats starts loading line stats if the Contributors tab is
// showing and ranks by lines, and they are neither loaded nor loading.
func (m *model) maybeLoadLineStats() tea.Cmd {
	if m.activeTab != TabContributors || m.lineStatsLoaded || m.lineStatsLoading || m.commits == nil {
		return nil
	}
	cp, ok := m.pages[TabContributors].(*contributorsPage)
	if !ok || cp.sortBy != sortByLines {
		return nil
	}
	m.lineStatsLoading = true
	return m.loadCommitLineStats()
}

func (m *model) applyFilter() {
	m.filterErr = nil
	if m.filterQuery == "" {
		m.filterExpr = nil
		m.filteredStats = m.stats
		m.propagateStats()
		return
	}
	expr, err := ParseFilter(m.filterQuery)
	if err != nil {
		m.filterErr = err
		return
	}
	m.filterExpr = expr
	if FilterNeedsBranches(m.filterExpr) {
		PopulateBranchHashes(m.filterExpr, m.repo)
	}
	m.recomputeFilteredStats()
}

func (m *model) recomputeFilteredStats() {
	if m.filterExpr == nil {
		m.filteredStats = m.stats
		m.propagateStats()
		return
	}

	// If the filter needs file info and we don't have it yet, trigger a re-scan.
	source := m.commits
	if FilterNeedsFiles(m.filterExpr) {
		if m.commitsWithFiles != nil {
			source = m.commitsWithFiles
		}
		// If we haven't loaded files yet, filteredStats will be approximate
		// (path filters won't match). The re-scan command is triggered in Update.
	}

	filtered := FilterCommits(source, m.filterExpr)
	m.filteredStats = CommitsToDailyStats(filtered)
	m.propagateStats()
}

func (m *model) rangeCutoff() time.Time {
	r := rangePresets[m.rangeIdx]
	if r.days == 0 {
		return time.Time{} // no cutoff
	}
	return truncateToDay(time.Now()).AddDate(0, 0, -r.days)
}

func (m *model) propagateStats() {
	cutoff := m.rangeCutoff()
	stats := applyRangeCutoff(m.filteredStats, cutoff)
	sm := statsMsg{stats: stats}
	for i, p := range m.pages {
		updated, _ := p.Update(sm)
		m.pages[i] = updated
	}

	// Propagate filtered commits for pages that need them.
	// Prefer commitsWithFiles when available (needed by Health tab).
	source := m.commits
	if m.commitsWithFiles != nil {
		source = m.commitsWithFiles
	}
	if m.filterExpr != nil {
		source = FilterCommits(source, m.filterExpr)
	}
	source = applyRangeCutoffCommits(source, cutoff)
	cdMsg := commitsDataMsg{commits: source, filtered: m.filterExpr != nil, shallow: m.shallow, lines: m.lineStatsLoaded}
	for i, p := range m.pages {
		updated, _ := p.Update(cdMsg)
		m.pages[i] = updated
	}

	// Re-propagate tags with range cutoff and filter.
	if m.tagsLoaded {
		m.propagateTags(source)
	}
}

func (m *model) propagateTags(filteredCommits []CommitInfo) {
	cutoff := m.rangeCutoff()
	filtered := applyRangeCutoffTags(m.tags, cutoff)

	// If a filter is active, only keep tags whose commit is in the filtered set.
	if m.filterExpr != nil && len(filteredCommits) > 0 {
		hashes := make(map[string]bool, len(filteredCommits))
		for _, c := range filteredCommits {
			hashes[c.Hash] = true
		}
		var matched []TagInfo
		for _, t := range filtered {
			if hashes[t.CommitHash] {
				matched = append(matched, t)
			}
		}
		filtered = matched
	}

	msg := tagsDataMsg{tags: filtered, commitsSince: m.commitsSince, sinceTag: m.sinceTag}
	for i, p := range m.pages {
		updated, _ := p.Update(msg)
		m.pages[i] = updated
	}
}

func applyRangeCutoffTags(tags []TagInfo, cutoff time.Time) []TagInfo {
	if cutoff.IsZero() || len(tags) == 0 {
		return tags
	}
	var result []TagInfo
	for _, t := range tags {
		if !t.Date.Before(cutoff) {
			result = append(result, t)
		}
	}
	return result
}

func applyRangeCutoff(stats []DayStat, cutoff time.Time) []DayStat {
	if cutoff.IsZero() || len(stats) == 0 {
		return stats
	}
	for i, s := range stats {
		if !s.Date.Before(cutoff) {
			return stats[i:]
		}
	}
	return nil
}

func applyRangeCutoffCommits(commits []CommitInfo, cutoff time.Time) []CommitInfo {
	if cutoff.IsZero() || len(commits) == 0 {
		return commits
	}
	var result []CommitInfo
	for i := range commits {
		if !commits[i].Date.Before(cutoff) {
			result = append(result, commits[i])
		}
	}
	return result
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.filterInput.Width = m.width - 20
		if m.filterInput.Width < 20 {
			m.filterInput.Width = 20
		}

	case commitsMsg:
		m.commits = msg.commits
		m.branch = msg.branch
		m.shallow = msg.shallow
		m.err = msg.err
		m.mailmap = msg.mailmap
		m.loading = false
		m.stats = CommitsToDailyStats(m.commits)
		m.filteredStats = m.stats
		m.propagateStats()
		// After a refresh, reload line stats if Contributors still ranks by them.
		lineStatsCmd := m.maybeLoadLineStats()
		// Start loading tags in background.
		if !m.tagsLoaded && !m.tagsLoading {
			m.tagsLoading = true
			repo := m.repo
			return m, tea.Batch(lineStatsCmd, func() tea.Msg {
				tags, err := CollectTags(repo)
				sinceTag, commitsSince := "", 0
				if err == nil {
					sinceTag, commitsSince = CommitsSinceLatestTag(repo, tags)
				}
				return tagsDataMsg{tags: tags, commitsSince: commitsSince, sinceTag: sinceTag, err: err}
			})
		}
		return m, lineStatsCmd

	case commitDiffMsg:
		// Route diff result to the commits page.
		updated, _ := m.pages[TabCommits].Update(msg)
		m.pages[TabCommits] = updated
		return m, nil

	case commitsWithFilesMsg:
		if msg.scan != m.scan {
			return m, nil
		}
		m.filtering = false
		// Line stats carry file lists too; keep them if they came in first.
		if msg.err == nil && !m.lineStatsLoaded {
			m.commitsWithFiles = msg.commits
			m.recomputeFilteredStats()
		}
		return m, nil

	case commitsWithLinesMsg:
		if msg.scan != m.scan {
			return m, nil
		}
		m.lineStatsLoading = false
		if msg.err == nil {
			m.lineStatsLoaded = true
			m.commitsWithFiles = msg.commits
			m.recomputeFilteredStats()
		}
		return m, nil

	case needLineStatsMsg:
		return m, m.maybeLoadLineStats()

	case branchesDataMsg:
		m.branchesLoading = false
		m.branchesLoaded = true
		for i, p := range m.pages {
			updated, _ := p.Update(msg)
			m.pages[i] = updated
		}
		return m, nil

	case tagsDataMsg:
		m.tagsLoading = false
		m.tagsLoaded = true
		m.tags = msg.tags
		m.commitsSince = msg.commitsSince
		m.sinceTag = msg.sinceTag
		// Build filtered commits for tag filtering.
		cutoff := m.rangeCutoff()
		source := m.commits
		if m.commitsWithFiles != nil {
			source = m.commitsWithFiles
		}
		if m.filterExpr != nil {
			source = FilterCommits(source, m.filterExpr)
		}
		source = applyRangeCutoffCommits(source, cutoff)
		m.propagateTags(source)
		return m, nil

	case healthTreeMsg:
		m.healthLoading = false
		m.healthLoaded = true
		// Send tree data to the health page.
		for i, p := range m.pages {
			updated, _ := p.Update(msg)
			m.pages[i] = updated
		}
		return m, nil

	case tea.MouseMsg:
		if m.loading || m.err != nil || m.filterActive {
			return m, nil
		}
		click := msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft
		if m.optionsOpen {
			if !click {
				return m, nil
			}
			pageHeight := max(m.height-chromeTopHeight-chromeBottomHeight, 1)
			row, inside := optionRowAt(msg.X, msg.Y-chromeTopHeight, m.width, pageHeight)
			if !inside {
				m.optionsOpen = false
				return m, nil
			}
			if row < 0 {
				return m, nil
			}
			// Change the clicked option the same way the keyboard does.
			m.optionsCursor = row
			return m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		}
		switch {
		case wheelStep(msg) != 0:
			updated, cmd := m.pages[m.activeTab].Update(msg)
			m.pages[m.activeTab] = updated
			return m, cmd
		case click && msg.Y == tabBarRow:
			if tab := tabAt(msg.X); tab >= 0 {
				m.activeTab = tab
			}
		case click && msg.Y == m.height-1:
			if b, ok := bindingAt(m.bottomBindings(), msg.X); ok && b.click != "" {
				return m.Update(keyMsgFor(b.click))
			}
		}

	case tea.KeyMsg:
		// Options menu mode.
		if m.optionsOpen {
			var cmd tea.Cmd
			switch msg.String() {
			case "esc", "o", "q":
				m.optionsOpen = false
			case "up", "k":
				if m.optionsCursor > 0 {
					m.optionsCursor--
				}
			case "down", "j":
				if m.optionsCursor < optionCount-1 {
					m.optionsCursor++
				}
			case "left", "right", "h", "l", "enter":
				if m.optionsCursor == 0 {
					// Cycle through available themes.
					names := availableThemeNames(m)
					current := -1
					for i, n := range names {
						if n == m.theme.Name {
							current = i
							break
						}
					}
					next := (current + 1) % len(names)
					cfg := m.ToConfig()
					cfg.ThemeName = names[next]
					m.theme = ResolveTheme(cfg)
					ApplyTheme(m.theme)
					_ = SaveConfig(m.ToConfig())
				}
				if m.optionsCursor == 1 {
					m.truecolor = !m.truecolor
					if m.truecolor {
						lipgloss.SetColorProfile(termenv.TrueColor)
					} else {
						lipgloss.SetColorProfile(termenv.ANSI256)
					}
					_ = SaveConfig(m.ToConfig())
				}
				if m.optionsCursor == 2 {
					if m.graphSymbol == GraphBraille {
						m.graphSymbol = GraphBlock
					} else {
						m.graphSymbol = GraphBraille
					}
					msg := graphSymbolMsg{symbol: m.graphSymbol}
					for i, p := range m.pages {
						updated, _ := p.Update(msg)
						m.pages[i] = updated
					}
					_ = SaveConfig(m.ToConfig())
				}
				if m.optionsCursor == 3 {
					m.mouse = !m.mouse
					if m.mouse {
						cmd = tea.EnableMouseCellMotion
					} else {
						cmd = tea.DisableMouse
					}
					_ = SaveConfig(m.ToConfig())
				}
			}
			return m, cmd
		}

		// Filter input mode.
		if m.filterActive {
			switch msg.String() {
			case "enter":
				m.filterQuery = m.filterInput.Value()
				m.filterActive = false
				m.filterInput.Blur()
				m.applyFilter()

				// If filter needs files and we don't have them, trigger re-scan.
				if m.filterExpr != nil && FilterNeedsFiles(m.filterExpr) && m.commitsWithFiles == nil && !m.filtering {
					m.filtering = true
					return m, m.loadCommitFiles()
				}
				return m, nil
			case "esc":
				m.filterActive = false
				m.filterInput.Blur()
				return m, nil
			default:
				var cmd tea.Cmd
				m.filterInput, cmd = m.filterInput.Update(msg)
				return m, cmd
			}
		}

		// A page in a text input or its own sub-view gets every key, so that
		// typing does not trigger the global shortcuts below.
		if m.pageCapturesKeys() {
			if msg.String() == "ctrl+c" {
				return m, tea.Quit
			}
			updated, cmd := m.pages[m.activeTab].Update(msg)
			m.pages[m.activeTab] = updated
			return m, cmd
		}

		// Normal mode.
		switch msg.String() {
		case "q", "ctrl+c":
			return m, tea.Quit
		case "/":
			m.filterActive = true
			m.filterInput.Focus()
			return m, m.filterInput.Cursor.BlinkCmd()
		case "esc":
			// On commits tab with active search, clear the search first.
			if m.activeTab == TabCommits {
				if cp, ok := m.pages[TabCommits].(*commitsPage); ok && cp.searchQuery != "" {
					updated, cmd := m.pages[TabCommits].Update(msg)
					m.pages[TabCommits] = updated
					return m, cmd
				}
			}
			// On files tab with an active path filter, clear that first.
			if m.activeTab == TabFiles {
				if hp, ok := m.pages[TabFiles].(*healthPage); ok && hp.pathPattern != "" {
					updated, cmd := m.pages[TabFiles].Update(msg)
					m.pages[TabFiles] = updated
					return m, cmd
				}
			}
			// Clear filter.
			if m.filterQuery != "" {
				m.filterQuery = ""
				m.filterExpr = nil
				m.filterErr = nil
				m.filterInput.SetValue("")
				m.filteredStats = m.stats
				m.propagateStats()
				return m, nil
			}
		case "1":
			m.activeTab = TabSummary
		case "2":
			m.activeTab = TabActivity
		case "3":
			m.activeTab = TabContributors
		case "4":
			m.activeTab = TabBranches
		case "5":
			m.activeTab = TabFiles
		case "6":
			m.activeTab = TabReleases
		case "7":
			m.activeTab = TabCommits
		case "+", "=":
			if m.rangeIdx < len(rangePresets)-1 {
				m.rangeIdx++
				m.propagateStats()
			}
			return m, nil
		case "-", "_":
			if m.rangeIdx > 0 {
				m.rangeIdx--
				m.propagateStats()
			}
			return m, nil
		case "r":
			// Manual refresh: re-scan the repository.
			m.scan++
			m.loading = true
			m.commits = nil
			m.commitsWithFiles = nil
			m.stats = nil
			m.filteredStats = nil
			m.tags = nil
			m.tagsLoaded = false
			m.tagsLoading = false
			m.branchesLoaded = false
			m.branchesLoading = false
			m.healthLoaded = false
			m.healthLoading = false
			m.lineStatsLoaded = false
			m.lineStatsLoading = false
			m.filtering = false
			m.commitsSince = 0
			m.sinceTag = ""
			return m, loadCommits(m.repo)
		case "o":
			m.optionsOpen = true
			m.optionsCursor = 0
		case "tab":
			m.activeTab = (m.activeTab + 1) % len(m.pages)
		case "shift+tab":
			m.activeTab = (m.activeTab - 1 + len(m.pages)) % len(m.pages)
		default:
			// Delegate to active page.
			if m.activeTab >= 0 && m.activeTab < len(m.pages) {
				updated, cmd := m.pages[m.activeTab].Update(msg)
				m.pages[m.activeTab] = updated
				return m, cmd
			}
		}
	}

	// Trigger branch data loading when Branches tab is active.
	if m.activeTab == TabBranches && !m.branchesLoaded && !m.branchesLoading {
		m.branchesLoading = true
		repo := m.repo
		mm := m.mailmap
		return m, func() tea.Msg {
			branches, err := CollectBranches(repo, mm)
			return branchesDataMsg{branches: branches, err: err}
		}
	}

	// Trigger line stats loading when Contributors ranks by lines. They
	// include file lists, so no separate file load is needed then.
	if cmd := m.maybeLoadLineStats(); cmd != nil {
		return m, cmd
	}

	// Trigger file data loading for Contributors ownership view.
	if m.activeTab == TabContributors && m.commitsWithFiles == nil && !m.filtering && !m.lineStatsLoading {
		m.filtering = true
		return m, m.loadCommitFiles()
	}

	// Trigger health data loading when Health tab is active.
	if m.activeTab == TabFiles && !m.healthLoaded && !m.healthLoading {
		m.healthLoading = true
		repo := m.repo
		cmds := []tea.Cmd{
			func() tea.Msg {
				lineCounts, err := CollectFileLineCounts(repo)
				return healthTreeMsg{lineCounts: lineCounts, err: err}
			},
		}
		// Also load commits with files if not already loaded.
		if m.commitsWithFiles == nil && !m.filtering {
			m.filtering = true
			cmds = append(cmds, m.loadCommitFiles())
		}
		return m, tea.Batch(cmds...)
	}

	return m, nil
}

func (m model) View() string {
	if m.width == 0 || m.height == 0 {
		return ""
	}
	if m.loading {
		return "\n  Scanning repository..."
	}
	if m.err != nil {
		return fmt.Sprintf("\n  Error: %v\n", m.err)
	}

	var b strings.Builder

	// Top bar.
	b.WriteString(m.viewTopBar())
	b.WriteString("\n")

	// Tab bar.
	b.WriteString(m.viewTabBar())
	b.WriteString("\n")

	// Page content.
	pageHeight := m.height - chromeTopHeight - chromeBottomHeight
	if pageHeight < 1 {
		pageHeight = 1
	}

	var content string
	if m.optionsOpen {
		content = m.viewOptions(m.width, pageHeight)
	} else {
		content = m.pages[m.activeTab].View(m.width, pageHeight)
	}

	// Pad or truncate content to fill the page area.
	lines := strings.Split(content, "\n")
	for len(lines) < pageHeight {
		lines = append(lines, "")
	}
	if len(lines) > pageHeight {
		lines = lines[:pageHeight]
	}
	b.WriteString(strings.Join(lines, "\n"))
	b.WriteString("\n")

	// Bottom bar or filter input.
	b.WriteString(m.viewBottomBar())

	return b.String()
}

func (m model) viewTopBar() string {
	topBarStyle := lipgloss.NewStyle().
		Background(chromeBg).
		Foreground(brightColor).
		Bold(true)

	branchStyle := lipgloss.NewStyle().
		Background(chromeBg).
		Foreground(accentColor)

	dimOnBar := lipgloss.NewStyle().
		Background(chromeBg).
		Foreground(mutedColor)

	left := topBarStyle.Render(" gittop") +
		dimOnBar.Render(": ") +
		topBarStyle.Render(m.repoPath) +
		dimOnBar.Render("  ") +
		branchStyle.Render(m.branch)
	if m.shallow {
		shallowStyle := lipgloss.NewStyle().
			Background(chromeBg).
			Foreground(warningColor)
		left += dimOnBar.Render(" ") + shallowStyle.Render("(shallow)")
	}

	// Show filter indicator.
	filterIndicator := ""
	if m.filterQuery != "" {
		filterStyle := lipgloss.NewStyle().
			Background(chromeBg).
			Foreground(tagColor).
			Bold(true)
		filterIndicator = dimOnBar.Render("  ") + filterStyle.Render("filter: "+m.filterQuery)
	}
	if m.filtering {
		filterIndicator += dimOnBar.Render(" (scanning files...)")
	}

	// Range indicator.
	rangeStyle := lipgloss.NewStyle().
		Background(chromeBg).
		Foreground(positiveColor).
		Bold(true)
	rangeIndicator := dimOnBar.Render("  ") + rangeStyle.Render(rangePresets[m.rangeIdx].label)

	gap := m.width - lipgloss.Width(left) - lipgloss.Width(filterIndicator) - lipgloss.Width(rangeIndicator) - 1
	if gap < 0 {
		gap = 0
	}
	filler := lipgloss.NewStyle().Background(chromeBg).Render(strings.Repeat(" ", gap))

	return left + filterIndicator + filler + rangeIndicator + dimOnBar.Render(" ")
}

// tabAt returns the index of the tab drawn at column x of the tab bar, or -1
// if there is none. It must match the layout in viewTabBar.
func tabAt(x int) int {
	start := 0
	for i, name := range tabNames {
		// Label plus one cell of padding on each side.
		w := lipgloss.Width(fmt.Sprintf("[%d] %s", i+1, name)) + 2
		if x >= start && x < start+w {
			return i
		}
		start += w
	}
	return -1
}

func (m model) viewTabBar() string {
	var parts []string

	for i, name := range tabNames {
		key := fmt.Sprintf("%d", i+1)
		if i == m.activeTab {
			tab := lipgloss.NewStyle().
				Background(tabActiveBg).
				Foreground(tabActiveFg).
				Bold(true).
				Padding(0, 1).
				Render(fmt.Sprintf("[%s] %s", key, name))
			parts = append(parts, tab)
		} else {
			tab := lipgloss.NewStyle().
				Background(tabInactiveBg).
				Foreground(mutedColor).
				Padding(0, 1).
				Render(fmt.Sprintf(" %s  %s", key, name))
			parts = append(parts, tab)
		}
	}

	tabContent := lipgloss.JoinHorizontal(lipgloss.Top, parts...)

	gap := m.width - lipgloss.Width(tabContent)
	if gap < 0 {
		gap = 0
	}
	filler := lipgloss.NewStyle().Background(tabInactiveBg).Render(strings.Repeat(" ", gap))

	return tabContent + filler
}

// keyBinding is one entry in the bottom bar.
type keyBinding struct {
	key, desc string
	click     string // key a mouse click sends, empty if not clickable
}

// bottomBindings returns the entries of the bottom bar, left to right.
func (m model) bottomBindings() []keyBinding {
	bindings := []keyBinding{
		{"1-7", "pages", ""},
		{"tab", "next", "tab"},
		{"+/-", "range", ""},
		{"/", "filter", "/"},
		{"o", "options", "o"},
		{"r", "refresh", "r"},
		{"q", "quit", "q"},
	}

	if m.filterQuery != "" {
		bindings = append(bindings, keyBinding{"esc", "clear filter", "esc"})
	}

	// While the page takes every key, the bindings above do nothing.
	if m.pageCapturesKeys() {
		for i := range bindings {
			bindings[i].click = ""
		}
	}

	// Page-specific bindings.
	if m.activeTab == TabSummary {
		bindings = append(bindings,
			keyBinding{"d/w/m/y", "granularity", ""},
		)
	}
	if m.activeTab == TabBranches {
		bindings = append(bindings,
			keyBinding{"s/S", "sort/order", ""},
			keyBinding{"j/k", "scroll", ""},
		)
	}
	if m.activeTab == TabActivity {
		bindings = append(bindings,
			keyBinding{"v", "cycle view", "v"},
		)
	}
	if m.activeTab == TabContributors {
		bindings = append(bindings,
			keyBinding{"v", "cycle view", "v"},
			keyBinding{"s", "sort", "s"},
			keyBinding{"j/k", "scroll", ""},
		)
	}
	if m.activeTab == TabReleases {
		bindings = append(bindings,
			keyBinding{"v", "cycle view", "v"},
			keyBinding{"j/k", "scroll", ""},
		)
	}
	if m.activeTab == TabCommits {
		if cp, ok := m.pages[TabCommits].(*commitsPage); ok && cp.showDiff {
			bindings = append(bindings,
				keyBinding{"esc", "back", "esc"},
				keyBinding{"j/k", "scroll", ""},
				keyBinding{"g/G", "top/bottom", ""},
			)
		} else if cp, ok := m.pages[TabCommits].(*commitsPage); ok && cp.searching {
			bindings = append(bindings,
				keyBinding{"enter", "search", "enter"},
				keyBinding{"esc", "cancel", "esc"},
			)
		} else {
			bindings = append(bindings,
				keyBinding{"enter", "open diff", "enter"},
				keyBinding{"s", "search", "s"},
				keyBinding{"j/k", "scroll", ""},
				keyBinding{"g/G", "top/bottom", ""},
			)
			if cp, ok := m.pages[TabCommits].(*commitsPage); ok && cp.searchQuery != "" {
				bindings = append(bindings, keyBinding{"esc", "clear search", "esc"})
			}
		}
	}
	if m.activeTab == TabFiles {
		hp, _ := m.pages[TabFiles].(*healthPage)
		if hp != nil && hp.editing {
			bindings = append(bindings,
				keyBinding{"enter", "apply", "enter"},
				keyBinding{"esc", "cancel", "esc"},
			)
		} else {
			bindings = append(bindings,
				keyBinding{"v", "cycle view", "v"},
				keyBinding{"f", "file filter", "f"},
			)
			if hp != nil && hp.pathPattern != "" {
				bindings = append(bindings, keyBinding{"esc", "clear file filter", "esc"})
			}
		}
	}

	return bindings
}

// bindingWidth is the number of columns a binding takes in the bottom bar.
func bindingWidth(b keyBinding) int {
	return lipgloss.Width(b.key) + lipgloss.Width(b.desc) + 2
}

// bindingAt returns the binding drawn at column x of the bottom bar. It must
// match the layout in viewBottomBar.
func bindingAt(bindings []keyBinding, x int) (keyBinding, bool) {
	start := 0
	for _, b := range bindings {
		w := bindingWidth(b)
		if x >= start && x < start+w {
			return b, true
		}
		start += w + 2 // separator
	}
	return keyBinding{}, false
}

// keyMsgFor builds the key message a click on a binding stands for.
func keyMsgFor(key string) tea.KeyMsg {
	switch key {
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
}

func (m model) viewBottomBar() string {
	barStyle := lipgloss.NewStyle().
		Background(chromeBg).
		Foreground(mutedColor)

	keyStyle := lipgloss.NewStyle().
		Background(chromeBg).
		Foreground(brightColor).
		Bold(true)

	// Filter input mode.
	if m.filterActive {
		promptStyle := lipgloss.NewStyle().
			Background(chromeBg).
			Foreground(tagColor).
			Bold(true)

		inputView := m.filterInput.View()
		content := promptStyle.Render(" / ") + inputView

		gap := m.width - lipgloss.Width(content)
		if gap < 0 {
			gap = 0
		}
		filler := barStyle.Render(strings.Repeat(" ", gap))
		return content + filler
	}

	// Normal bottom bar.
	bindings := m.bottomBindings()

	var parts []string
	for _, bind := range bindings {
		parts = append(parts, " "+keyStyle.Render(bind.key)+" "+barStyle.Render(bind.desc))
	}

	content := barStyle.Render("") + strings.Join(parts, barStyle.Render("  "))

	// Show filter error if any.
	if m.filterErr != nil {
		errStyle := lipgloss.NewStyle().
			Background(chromeBg).
			Foreground(errorColor).
			Bold(true)
		content += errStyle.Render("  " + m.filterErr.Error())
	}

	gap := m.width - lipgloss.Width(content)
	if gap < 0 {
		gap = 0
	}
	filler := barStyle.Render(strings.Repeat(" ", gap))

	return content + filler
}

// optionRowAt reports what the options menu shows at position (x, y) of a page
// area of the given size: whether the position is inside the menu, and the
// index of the option row there, or -1. It must match the layout in
// viewOptions.
func optionRowAt(x, y, width, height int) (row int, inside bool) {
	boxWidth := optionsInnerWidth + 2
	boxHeight := optionCount + 6 // border, title, blank, options, blank, hint, border

	// Same rounding as lipgloss.Place with lipgloss.Center.
	gapX := max(width-boxWidth, 0)
	gapY := max(height-boxHeight, 0)
	left := gapX - int(math.Round(float64(gapX)*0.5))
	top := gapY - int(math.Round(float64(gapY)*0.5))

	if x < left || x >= left+boxWidth || y < top || y >= top+boxHeight {
		return -1, false
	}
	row = y - top - 3 // border, title, blank
	if row < 0 || row >= optionCount {
		return -1, true
	}
	return row, true
}

func (m model) viewOptions(width, height int) string {
	type option struct {
		label string
		value string
	}
	truecolorName := "False"
	if m.truecolor {
		truecolorName = "True"
	}
	graphSymbolName := "Braille"
	if m.graphSymbol == GraphBlock {
		graphSymbolName = "Block"
	}
	mouseName := "Off"
	if m.mouse {
		mouseName = "On"
	}
	options := []option{
		{"Color theme", m.theme.Name},
		{"Truecolor", truecolorName},
		{"Graph symbol", graphSymbolName},
		{"Mouse", mouseName},
	}

	innerWidth := optionsInnerWidth

	borderStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(modalBorder).
		Background(modalBg)

	optTitleStyle := lipgloss.NewStyle().
		Foreground(accentColor).
		Bold(true).
		Background(modalBg).
		Width(innerWidth)

	normalLabel := lipgloss.NewStyle().
		Foreground(mutedColor).
		Background(modalBg)

	normalValue := lipgloss.NewStyle().
		Foreground(brightColor).
		Background(modalBg)

	selectedStyle := lipgloss.NewStyle().
		Foreground(brightColor).
		Bold(true).
		Background(tabActiveBg)

	hintStyle := lipgloss.NewStyle().
		Foreground(dimColor).
		Background(modalBg).
		Width(innerWidth)

	bgStyle := lipgloss.NewStyle().
		Background(modalBg)

	var rows []string
	rows = append(rows, optTitleStyle.Render(" Options"))
	rows = append(rows, bgStyle.Render(strings.Repeat(" ", innerWidth)))

	for i, opt := range options {
		valueStr := "‹ " + opt.value + " ›"
		gap := innerWidth - len(opt.label) - len(valueStr) - 2 // -2 for leading/trailing space
		if gap < 1 {
			gap = 1
		}
		if i == m.optionsCursor {
			line := selectedStyle.Render(" " + opt.label + strings.Repeat(" ", gap) + valueStr + " ")
			rows = append(rows, line)
		} else {
			line := normalLabel.Render(" "+opt.label) +
				bgStyle.Render(strings.Repeat(" ", gap)) +
				normalValue.Render(valueStr+" ")
			rows = append(rows, line)
		}
	}

	rows = append(rows, bgStyle.Render(strings.Repeat(" ", innerWidth)))
	rows = append(rows, hintStyle.Render(" esc: close  j/k: nav  h/l: change"))

	content := strings.Join(rows, "\n")
	box := borderStyle.Render(content)

	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box)
}
