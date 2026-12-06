package gui

import (
	"cmp"
	"context"
	"fmt"
	"github.com/tyler-builds/jamb/access"
	"github.com/tyler-builds/solo/internal/agent"
	"github.com/tyler-builds/solo/internal/launch"
	"maps"
	"os"
	"strconv"

	"github.com/tyler-builds/jamb/dialog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/tyler-builds/jamb/icons"
	"github.com/tyler-builds/jamb/ui"

	"github.com/tyler-builds/solo/internal/core"
	"github.com/tyler-builds/solo/internal/version"
)

// modelPicker shows a thread's model and effort in its message box, and changes them.
func (a *App) modelPicker(ctx *ui.Context, v core.ThreadView) ui.Element {
	t := ctx.Theme()
	cfg := a.cfg.Get()
	// Shares Settings' check of Claude Code, which lists the models.
	claude := a.claudeQuery(ctx, strings.TrimSpace(cfg.ClaudePath), ui.QueryStaleTime(10*time.Minute))
	models := claude.Data.Models
	model := v.Model
	if model == "" {
		model = cfg.WorkerModel
	}
	label := model
	for _, o := range modelChoices(models, model) {
		if o.Value == model {
			label = o.Label
		}
	}
	// The effort it runs at: its own, else Settings', else Claude Code's default for the model.
	def := cmp.Or(cfg.WorkerEffort, defaultEffort(model))
	effortLabel := cmp.Or(effortName(cmp.Or(v.Effort, def)), "Default effort")
	id, effort := v.ID, v.Effort
	set := func(m, e string) {
		a.run("Changing the model", func(ctx context.Context) error { return a.b.SetThreadModel(ctx, id, m, e) })
	}
	trigger := ui.Div().Row().Align(ui.Center).Gap(4).PaddingX(space2).Height(ui.Px(26)).Radius(radiusS).
		Cursor(ui.CursorPointer).Hover(ui.Style{Background: t.SurfaceHover}).
		Role(access.RoleButton).Label("Model and effort").Tooltip("Model and effort for this thread").
		Child(ui.Text(label + " · " + effortLabel).FontSize(12).TextColor(t.TextMuted).NoWrap()).
		Child(ui.Icon(icons.ChevronDown).Size(12).Color(t.TextSubtle))
	return ui.DropdownMenu(trigger, func() []ui.MenuItem {
		items := []ui.MenuItem{ui.MenuSection("Model")}
		for _, o := range modelChoices(models, model) {
			m := o.Value
			items = append(items, ui.MenuItem{Label: o.Label, Check: ui.MenuCheckRadio, Checked: m == model,
				OnClick: func() { set(m, effort) }})
		}
		items = append(items, ui.MenuSeparator(), ui.MenuSection("Effort"))
		for _, o := range effortChoicesFrom(models, model, effort, def) {
			e := o.Value
			items = append(items, ui.MenuItem{Label: o.Label, Check: ui.MenuCheckRadio, Checked: e == effort,
				OnClick: func() { set(model, e) }})
		}
		return items
	}).Key("model-" + v.ID)
}

// claudeQuery checks the Claude Code that Solo runs with path as the Settings path ("" to find it). The
// check is shared by key: Settings, the first-run setup and the model pickers read one result.
func (a *App) claudeQuery(ctx *ui.Context, path string, opts ...ui.QueryOption) ui.QueryResult[core.ClaudeStatus] {
	return ui.Query(ctx, "claude:"+path, func(c context.Context) (core.ClaudeStatus, error) {
		return a.b.CheckClaude(c, path), nil
	}, opts...)
}

// claudeWhere says where Claude Code was found: its path and how it was found, with fromSetting for
// a path the user set.
func claudeWhere(st core.ClaudeStatus, fromSetting string) string {
	if st.Path == "" {
		return "Not found"
	}
	return st.Path + " · " + map[string]string{"setting": fromSetting, "PATH": "found on PATH",
		"default location": "found in its default location", "bundled": "shipped with Solo"}[st.Source]
}

// withFolder adds a folder to the folders searched for repositories, written as Settings shows
// folders (~/…), unless it is there already.
func withFolder(folders []string, f string) []string {
	f = tildePath(strings.TrimSpace(f))
	if f == "" || slices.Contains(folders, f) {
		return folders
	}
	return append(slices.Clone(folders), f)
}

// chooseFolders asks for folders with the system's folder picker and hands over the ones picked; a
// picker that fails says so in a toast. Tests set App.pickFolder in its place.
func (a *App) chooseFolders(ctx *ui.Context, done func(paths []string)) {
	if a.pickFolder != nil {
		a.pickFolder(done)
		return
	}
	home, _ := os.UserHomeDir()
	ctx.Window().PickFolder(dialog.FileOptions{Title: "Add a repository folder", Folder: home}, func(r dialog.FileResult) {
		switch {
		case r.Err != nil:
			a.notify(ui.ToastError, "Couldn't open the folder picker", "Type the folder's path instead. "+r.Err.Error())
		case !r.Canceled && len(r.Paths) > 0:
			done(r.Paths)
		}
	})
}

// mergeMethods and onChecksFail are the choices for how pull requests merge and what happens when their
// checks fail or they conflict with their base, which Settings › Pull requests and the setup both offer.
var (
	mergeMethods = []ui.Option[string]{
		{Value: "squash", Label: "Squash"},
		{Value: "merge", Label: "Merge commit"},
		{Value: "rebase", Label: "Rebase"},
	}
	onChecksFail = []ui.Option[string]{
		{Value: core.ChecksFix, Label: "Solo fixes it"},
		{Value: core.ChecksNotify, Label: "Just notify me"},
	}
)

// appCommandHelp says what an app's command setting does, and what its box shows while empty: the app
// Solo found (found, a command line), or an example when it found none.
func appCommandHelp(what, found, example string) (help, hint string) {
	if found == "" {
		return what + " {path} marks where the folder goes.", "e.g. " + example
	}
	prog, _, _ := strings.Cut(found, " ")
	return what + " Leave empty to use " + filepath.Base(prog) + ".", filepath.Base(prog) + " … {path}"
}

// placeholderFor says what Solo uses when a command is left empty.
func placeholderFor(detected, what string) string {
	if detected == "" {
		return "None found; enter " + what + " command"
	}
	return "Detected: " + detected
}

// fallbackModels are offered until Claude Code reports its own list.
var fallbackModels = func() []ui.Option[string] {
	var out []ui.Option[string]
	for _, m := range core.ModelAliases {
		out = append(out, ui.Option[string]{Value: m, Label: strings.ToUpper(m[:1]) + m[1:]})
	}
	return out
}()

// modelChoices are the models Claude Code offers, keeping the current choice even when it's not
// listed.
func modelChoices(models []agent.ModelInfo, current string) []ui.Option[string] {
	var out []ui.Option[string]
	for _, m := range models {
		if m.Value == "default" {
			continue // the account default changes under the user; name a model instead
		}
		label := m.DisplayName
		if label == "" {
			label = m.Value
		}
		out = append(out, ui.Option[string]{Value: m.Value, Label: label})
	}
	if len(out) == 0 {
		out = slices.Clone(fallbackModels)
	}
	if current != "" && !slices.ContainsFunc(out, func(o ui.Option[string]) bool { return o.Value == current }) {
		out = append(out, ui.Option[string]{Value: current, Label: current})
	}
	return out
}

// claudeDefaultEffort is the effort Claude Code runs a model at when it is given none, by model alias
// or ID. Claude Code doesn't report it, so it is kept here, as t3code keeps it in its model manifest.
var claudeDefaultEffort = map[string]string{
	"default": "medium", "opus": "medium", "claude-opus-5-5": "medium",
	"sonnet": "high", "claude-sonnet-5-5": "high",
	"fable": "medium", "claude-fable-5-2": "medium", "claude-fable-5-1": "medium", "claude-fable-5": "medium",
	"haiku": "medium", "claude-haiku-5-5": "medium",
	"claude-opus-5": "high", "claude-opus-4-8": "high", "claude-opus-4-7": "xhigh", "claude-opus-4-6": "high",
	"claude-opus-4-5": "high", "claude-sonnet-5": "high", "claude-sonnet-4-6": "high",
}

// defaultEffort is the effort Claude Code gives the model by default, or "" when Solo doesn't know it.
func defaultEffort(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	m, _, _ = strings.Cut(m, "[") // "sonnet[1m]"
	return claudeDefaultEffort[m]
}

// effortName is an effort level as the pickers show it: "High".
func effortName(level string) string {
	if level == "" {
		return ""
	}
	return strings.ToUpper(level[:1]) + level[1:]
}

// effortChoices are the effort levels the model takes, the one Claude Code uses by default marked
// "(Default)": choosing it chooses none, and leaves it to Claude.
func effortChoices(models []agent.ModelInfo, model, current string) []ui.Option[string] {
	return effortChoicesFrom(models, model, current, defaultEffort(model))
}

// effortChoicesFrom is effortChoices with def as the level an empty effort stands for. A model whose
// default isn't known (def "") gets a Default option of its own, as before.
func effortChoicesFrom(models []agent.ModelInfo, model, current, def string) []ui.Option[string] {
	levels := core.EffortLevels
	for _, m := range models {
		if m.Value == model && len(m.EffortLevels) > 0 {
			levels = m.EffortLevels
		}
	}
	if !slices.Contains(levels, def) {
		def = ""
	}
	var out []ui.Option[string]
	if def == "" {
		out = append(out, ui.Option[string]{Value: "", Label: "Default"})
	}
	for _, l := range levels {
		o := ui.Option[string]{Value: l, Label: effortName(l)}
		if l == def {
			o.Label += " (Default)"
			if current != def { // the level chosen by name stays chosen by name
				o.Value = ""
			}
		}
		out = append(out, o)
	}
	if current != "" && !slices.Contains(levels, current) {
		out = append(out, ui.Option[string]{Value: current, Label: current})
	}
	return out
}

// repoRulesEditor edits the branch naming rules that replace the global ones for a repository: a row
// per repository, and a menu to add one.
func (a *App) repoRulesEditor(ctx *ui.Context, rules *ui.Signal[map[string]string]) ui.Element {
	t := ctx.Theme()
	cur := rules.Get()
	var rows []ui.Element
	for _, repo := range slices.Sorted(maps.Keys(cur)) {
		r := repo
		name := filepath.Base(r)
		rows = append(rows, ui.Div().Column().Gap(space2).PaddingLeft(space4).PaddingRight(space3).PaddingY(space3).
			Child(ui.Div().Row().Align(ui.Center).Gap(space2).
				Child(ui.Icon(icons.FolderGit2).Size(15).Color(t.TextMuted)).
				Child(ui.Text(name).FontSize(13).Medium().Grow(1).Truncate()).
				Child(ui.IconButton(icons.X).Ghost().Small().Label("Remove the rules for "+name).Tooltip("Use the rules above again").OnClick(func() {
					next := maps.Clone(rules.Peek())
					delete(next, r)
					rules.Set(next)
				}))).
			Child(ui.Div().PaddingRight(space1).Child(ui.Component(func(ctx *ui.Context) ui.Element {
				text := ui.Local(ctx, "rules", cur[r])
				return ui.TextArea(text).Placeholder("Rules for " + name).Label("Branch naming rules for " + name).
					MinRows(1).MaxHeight(ui.Px(120)).Width(ui.Full).
					OnChange(func(v string) {
						next := maps.Clone(rules.Peek())
						next[r] = v
						rules.Set(next)
					})
			}).Key("rules-"+r))))
	}
	var add []ui.MenuItem
	for _, repo := range a.repos.Get() {
		if _, ok := cur[repo]; ok {
			continue
		}
		r := repo
		add = append(add, ui.MenuItem{Label: filepath.Base(r), Icon: icons.FolderGit2, OnClick: func() {
			next := maps.Clone(rules.Peek())
			if next == nil {
				next = map[string]string{}
			}
			next[r] = ""
			rules.Set(next)
		}})
	}
	if len(rows) == 0 {
		rows = append(rows, ui.Div().PaddingX(space4).PaddingY(space3).
			Child(caption(ctx, "None yet.")))
	}
	if len(add) > 0 {
		rows = append(rows, ui.Div().Row().PaddingX(space3).PaddingY(space2).
			Child(ui.DropdownMenu(ui.Button("Add a repository").Icon(icons.Plus).Ghost().Small(),
				func() []ui.MenuItem { return add })))
	}
	return settingsSection(ctx, "Per-repository rules", "These replace the rules above for that repository.", nil, rows...)
}

// settingsTabs are Settings' pages, listed down its left side as t3code does.
var settingsTabs = []struct {
	value, label string
	icon         *icons.Icon
}{
	{"general", "General", icons.Settings2},
	{"repos", "Repositories", icons.FolderGit2},
	{"models", "Models", icons.Bot},
	{"branches", "Branches and commits", icons.GitBranch},
	{"prs", "Pull requests", icons.GitPullRequest},
	{"secrets", "Secrets", icons.KeyRound},
	{"remote", "Remote", icons.MonitorSmartphone},
	{"history", "History", icons.Archive},
}

// settingsNav is Settings' list of pages. Remote is listed with remote access (hasRemote), and Secrets
// with a backend that keeps them (hasSecrets): neither is managed from a web page.
func settingsNav(ctx *ui.Context, tab *ui.Signal[string], hasRemote, hasSecrets bool) ui.Element {
	t := ctx.Theme()
	nav := ui.Div().Column().Gap(2).Width(ui.Px(184)).Shrink(0).Role(access.RoleTabList).Label("Settings pages")
	compact := isCompact(ctx)
	if compact {
		// A row across the top, which scrolls sideways when the pages don't fit.
		nav = ui.Div().Row().Gap(2).Shrink(0).ScrollX().Role(access.RoleTabList).Label("Settings pages")
	}
	for _, p := range settingsTabs {
		if p.value == "remote" && !hasRemote || p.value == "secrets" && !hasSecrets {
			continue
		}
		value := p.value
		on := tab.Get() == value
		item := ui.Div().Row().Align(ui.Center).Gap(space2 + 2).PaddingX(space3).Height(ui.Px(34)).Radius(radiusS).
			Cursor(ui.CursorPointer).Role(access.RoleTab).Label(p.label).AccessSelected(on).Key("settings-tab-" + value).
			OnClick(func() { tab.Set(value) })
		if compact {
			item = item.Shrink(0)
		}
		icon, text := t.TextMuted, t.TextMuted
		if on {
			item = item.Background(t.SurfaceActive)
			icon, text = t.Text, t.Text
		} else {
			item = item.Hover(ui.Style{Background: t.SurfaceHover})
		}
		nav = nav.Child(item.
			Child(ui.Icon(p.icon).Size(15).Color(icon)).
			Child(ui.Text(p.label).FontSize(13).Medium().TextColor(text).NoWrap()))
	}
	return nav
}

// settingsPage is a page of Settings: its name, an optional line about it, and its sections.
func settingsPage(ctx *ui.Context, title, help string, sections ...ui.Element) ui.Element {
	t := ctx.Theme()
	head := ui.Div().Column().Gap(space1).PaddingX(1).
		Child(ui.Text(title).FontSize(20).FontWeight(ui.FontSemibold).TextColor(t.Text))
	if help != "" {
		head = head.Child(caption(ctx, help))
	}
	page := ui.Div().Column().Gap(space6).Child(head)
	for _, s := range sections {
		if s != nil {
			page = page.Child(s)
		}
	}
	return page
}

// settingsSection is a titled group of settings: rows in a rounded card, divided by rules (t3code's
// SettingsSection). The title is a small label lined up with the rows' names, over help when there is
// some; side is shown at its right.
// Nil rows are left out.
func settingsSection(ctx *ui.Context, title, help string, side ui.Element, rows ...ui.Element) ui.Element {
	t := ctx.Theme()
	label := ui.Div().Column().Gap(space1 + 2).Grow(1).MinWidth(ui.Px(0)).
		Child(ui.Text(strings.ToUpper(title)).FontSize(11).FontWeight(ui.FontSemibold).TextColor(t.TextSubtle))
	if help != "" {
		label = label.Child(caption(ctx, help))
	}
	head := ui.Div().Row().Align(ui.End).Gap(space2).PaddingLeft(space4 + 1).PaddingRight(space4 + 1).Child(label)
	if side != nil {
		head = head.Child(side)
	}
	card := ui.Div().Column().Radius(radiusL).Border(1, t.Border).Background(t.Background)
	n := 0
	for _, r := range rows {
		if r == nil {
			continue
		}
		cell := ui.Div().Column().Child(r)
		if n > 0 {
			cell = cell.BorderEdges(ui.Edges{Top: 1}, t.Border)
		}
		card = card.Child(cell)
		n++
	}
	return ui.Div().Column().Gap(space2).Child(head).Child(card)
}

// settingLabel is a setting's name over what it does.
func settingLabel(ctx *ui.Context, title, help string) *ui.DivElement {
	col := ui.Div().Column().Gap(2).Grow(1).MinWidth(ui.Px(0)).Child(subhead(title))
	if help != "" {
		col = col.Child(caption(ctx, help))
	}
	return col
}

// settingRow is one setting: its name and what it does on the left, its control on the right.
func settingRow(ctx *ui.Context, title, help string, control ui.Element) ui.Element {
	if isCompact(ctx) {
		// A narrow window keeps a small control, such as a switch, beside the name, and puts a wide one
		// under it.
		return ui.Div().Row().Wrap().Align(ui.Center).Gap(space3).PaddingX(space4).PaddingY(space3).MinHeight(ui.Px(60)).
			Child(settingLabel(ctx, title, help).Basis(ui.Px(180))).
			Child(ui.Div().Row().Wrap().Align(ui.Center).Gap(space2).MaxWidth(ui.Full).Child(control))
	}
	return ui.Div().Row().Align(ui.Center).Gap(space6).PaddingX(space4).PaddingY(space3).MinHeight(ui.Px(60)).
		Child(settingLabel(ctx, title, help)).
		Child(ui.Div().Row().Align(ui.Center).Gap(space2).Shrink(0).Child(control))
}

// versionRows say which Solo this is. A page that drives another machine's Solo has two versions: its
// own, the web app's, and the machine's, which can be older or newer.
func (a *App) versionRows(ctx *ui.Context) []ui.Element {
	shown := func(v string) ui.Element {
		return ui.Text(v).FontSize(13).TextColor(ctx.Theme().TextMuted).Selectable()
	}
	host, remote := a.b.(interface{ HostVersion() string })
	if !remote {
		return []ui.Element{settingRow(ctx, "Version", "This Solo.", shown(version.String()))}
	}
	machine := host.HostVersion()
	if machine == "" {
		machine = "Not reported" // a Solo from before it said
	}
	return []ui.Element{
		settingRow(ctx, "Web app", "This page.", shown(version.String())),
		settingRow(ctx, "Solo on "+cmp.Or(a.Machine, "the machine"), "The app this page drives.", shown(machine)),
	}
}

// settingBlock is a setting whose control needs the full width, such as a text box, under its name.
func settingBlock(ctx *ui.Context, title, help string, control ui.Element) ui.Element {
	return ui.Div().Column().Gap(space2 + 2).PaddingX(space4).PaddingY(space3).
		Child(settingLabel(ctx, title, help)).
		Child(control)
}

// Widths of the model and effort pickers, shared by their column labels.
const (
	modelPickW  = 150
	effortPickW = 150 // room for "Medium (Default)"
)

// pickerHeads labels the model and effort columns over a section's pickers.
func pickerHeads(ctx *ui.Context) ui.Element {
	t := ctx.Theme()
	if isCompact(ctx) {
		return nil // the pickers sit under each name there, not in columns
	}
	head := func(s string) ui.Element {
		return ui.Text(strings.ToUpper(s)).FontSize(11).FontWeight(ui.FontSemibold).TextColor(t.TextSubtle)
	}
	return ui.Div().Row().Gap(space2).
		Child(ui.Div().Width(ui.Px(modelPickW)).Child(head("Model"))).
		Child(ui.Div().Width(ui.Px(effortPickW)).Child(head("Effort")))
}

// settingsSaver saves Settings a moment after the last change, so typing doesn't save on every key.
type settingsSaver struct {
	timer *time.Timer
	last  core.Settings // what was last saved
	apply func(*core.Settings)
}

// settingsDialog edits Solo's settings, a page per area. Changes save as they're made, as in t3code.
func (a *App) settingsDialog(ctx *ui.Context) ui.Element {
	if !a.settings.Get() {
		return nil
	}
	return ui.Component(func(ctx *ui.Context) ui.Element {
		t := ctx.Theme()
		initial := a.b.Settings()
		folders := ui.Local(ctx, "folders", initial.Folders)
		newFolder := ui.Local(ctx, "new-folder", "")
		tab := ui.Local(ctx, "tab", cmp.Or(a.settingsTab, "general"))
		orchModel := ui.Local(ctx, "orch-model", initial.OrchestratorModel)
		workerModel := ui.Local(ctx, "worker-model", initial.WorkerModel)
		namingModel := ui.Local(ctx, "naming-model", initial.NamingModel)
		orchEffort := ui.Local(ctx, "orch-effort", initial.OrchestratorEffort)
		soloSession := ui.Local(ctx, "solo-session", fmt.Sprint(initial.SoloSessionTokens))
		workerEffort := ui.Local(ctx, "worker-effort", initial.WorkerEffort)
		namingEffort := ui.Local(ctx, "naming-effort", initial.NamingEffort)
		reviewModel := ui.Local(ctx, "card-review-model", initial.CardReviewModel)
		reviewEffort := ui.Local(ctx, "card-review-effort", initial.CardReviewEffort)
		reviewPrompt := ui.Local(ctx, "card-review-prompt", cmp.Or(initial.CardReviewPrompt, core.DefaultCardReviewerPrompt))
		branchRules := ui.Local(ctx, "branch-rules", initial.BranchRules)
		repoRules := ui.Local(ctx, "repo-rules", maps.Clone(initial.RepoBranchRules))
		autoMerge := ui.Local(ctx, "auto-merge", initial.AutoMerge)
		mergeMethod := ui.Local(ctx, "merge-method", initial.MergeMethod)
		onFail := ui.Local(ctx, "on-fail", initial.OnChecksFail)
		prModel := ui.Local(ctx, "pr-model", initial.PRModel)
		prEffort := ui.Local(ctx, "pr-effort", initial.PREffort)
		commitRules := ui.Local(ctx, "commit-rules", initial.CommitRules)
		prTitleRules := ui.Local(ctx, "pr-title-rules", initial.PRTitleRules)
		prDescRules := ui.Local(ctx, "pr-desc-rules", initial.PRDescriptionRules)
		prDescribe := ui.Local(ctx, "pr-describe", !initial.SkipPRDescription)
		prSkills := ui.Local(ctx, "pr-skills", slices.Clone(initial.PRSkills))
		prSkillMinutes := ui.Local(ctx, "pr-skill-minutes", fmt.Sprint(initial.PRSkillMinutes))
		editorCmd := ui.Local(ctx, "editor-cmd", initial.EditorCommand)
		terminalCmd := ui.Local(ctx, "terminal-cmd", initial.TerminalCommand)
		notifications := ui.Local(ctx, "notifications", !initial.NoNotifications)
		resume := ui.Local(ctx, "resume", !initial.NoResumeAfterRestart)
		detected := ui.Local(ctx, "detected", [2]string{launch.Detect("editor"), launch.Detect("terminal")}).Peek()
		showCosts := ui.Local(ctx, "show-costs", initial.ShowCosts)
		claudePath := ui.Local(ctx, "claude-path", initial.ClaudePath)
		checked := ui.Local(ctx, "claude-checked", strings.TrimSpace(initial.ClaudePath))
		saved := ui.Local(ctx, "saved", "") // "", "saving" or "saved"

		// Save what changed, a moment after the last change.
		apply := func(s *core.Settings) {
			s.Folders, s.ShowCosts, s.ClaudePath = folders.Get(), showCosts.Get(), strings.TrimSpace(claudePath.Get())
			s.EditorCommand, s.TerminalCommand = strings.TrimSpace(editorCmd.Get()), strings.TrimSpace(terminalCmd.Get())
			s.NoNotifications = !notifications.Get()
			s.NoResumeAfterRestart = !resume.Get()
			s.OrchestratorModel, s.WorkerModel, s.NamingModel = orchModel.Get(), workerModel.Get(), namingModel.Get()
			s.OrchestratorEffort, s.WorkerEffort, s.NamingEffort = orchEffort.Get(), workerEffort.Get(), namingEffort.Get()
			s.SoloSessionTokens, _ = strconv.Atoi(soloSession.Get())
			s.CardReviewModel, s.CardReviewEffort = reviewModel.Get(), reviewEffort.Get()
			s.CardReviewPrompt = customPrompt(reviewPrompt.Get(), core.DefaultCardReviewerPrompt)
			s.BranchRules, s.RepoBranchRules = strings.TrimSpace(branchRules.Get()), repoRules.Get()
			s.CommitRules = strings.TrimSpace(commitRules.Get())
			s.AutoMerge, s.MergeMethod, s.OnChecksFail = autoMerge.Get(), mergeMethod.Get(), onFail.Get()
			s.PRModel, s.PREffort, s.SkipPRDescription = prModel.Get(), prEffort.Get(), !prDescribe.Get()
			s.PRTitleRules, s.PRDescriptionRules = strings.TrimSpace(prTitleRules.Get()), strings.TrimSpace(prDescRules.Get())
			s.PRSkills = slices.Clone(prSkills.Get())
			if len(s.PRSkills) == 0 {
				s.PRSkills = nil
			}
			s.PRSkillMinutes, _ = strconv.Atoi(prSkillMinutes.Get())
		}
		saver := ui.Local(ctx, "saver", &settingsSaver{last: initial}).Peek()
		want := initial
		apply(&want)
		saveNow := func() {
			if saver.timer != nil {
				saver.timer.Stop()
				saver.timer = nil
			}
			if saver.apply == nil {
				return
			}
			do := saver.apply
			saver.apply = nil
			a.run("Saving settings", func(context.Context) error {
				err := a.b.UpdateSettings(do)
				a.onUI(func() {
					if err == nil && saver.apply == nil {
						saved.Set("saved")
					}
				})
				return err
			})
		}
		if !reflect.DeepEqual(want, saver.last) {
			saver.last = want
			snap := want
			saver.apply = func(s *core.Settings) {
				s.Folders, s.ShowCosts, s.ClaudePath = snap.Folders, snap.ShowCosts, snap.ClaudePath
				s.EditorCommand, s.TerminalCommand = snap.EditorCommand, snap.TerminalCommand
				s.NoNotifications, s.NoResumeAfterRestart = snap.NoNotifications, snap.NoResumeAfterRestart
				s.OrchestratorModel, s.WorkerModel, s.NamingModel = snap.OrchestratorModel, snap.WorkerModel, snap.NamingModel
				s.OrchestratorEffort, s.WorkerEffort, s.NamingEffort = snap.OrchestratorEffort, snap.WorkerEffort, snap.NamingEffort
				s.SoloSessionTokens = snap.SoloSessionTokens
				s.CardReviewModel, s.CardReviewEffort = snap.CardReviewModel, snap.CardReviewEffort
				s.CardReviewPrompt = snap.CardReviewPrompt
				s.BranchRules, s.RepoBranchRules = snap.BranchRules, snap.RepoBranchRules
				s.CommitRules = snap.CommitRules
				s.AutoMerge, s.MergeMethod, s.OnChecksFail = snap.AutoMerge, snap.MergeMethod, snap.OnChecksFail
				s.PRModel, s.PREffort, s.SkipPRDescription = snap.PRModel, snap.PREffort, snap.SkipPRDescription
				s.PRTitleRules, s.PRDescriptionRules = snap.PRTitleRules, snap.PRDescriptionRules
				s.PRSkills, s.PRSkillMinutes = snap.PRSkills, snap.PRSkillMinutes
			}
			if saver.timer != nil {
				saver.timer.Stop()
			}
			saver.timer = time.AfterFunc(600*time.Millisecond, func() { a.onUI(saveNow) })
			if saved.Peek() != "saving" {
				a.onUI(func() { saved.Set("saving") })
			}
		}
		closeDialog := func() {
			saveNow()
			a.settingsTab = "" // a page asked for opens it once
			a.settings.Set(false)
		}

		addPath := func(f string) { folders.Set(withFolder(folders.Peek(), f)) }
		add := func() {
			addPath(newFolder.Peek())
			newFolder.Set("")
		}
		pick := func() {
			a.chooseFolders(ctx, func(paths []string) {
				for _, p := range paths {
					addPath(p)
				}
			})
		}

		// Claude Code: what Solo found, and a path to use instead.
		claude := a.claudeQuery(ctx, checked.Get())
		check := func() {
			p := strings.TrimSpace(claudePath.Peek())
			if p == checked.Peek() {
				claude.Refetch()
				return
			}
			checked.Set(p)
		}
		var claudeRow ui.Element
		if st := claude.Data; claude.Loading || claude.Fetching {
			claudeRow = ui.Div().Row().Align(ui.Center).Gap(space3).PaddingX(space4).MinHeight(ui.Px(60)).
				Child(ui.ProgressRing().Size(16)).
				Child(muted(ctx, "Checking Claude Code…"))
		} else {
			icon, color, line := icons.CircleCheck, t.Success, "Claude Code "+st.Version
			if st.Account != "" {
				line += " · " + st.Account
			}
			if st.Err != "" {
				icon, color, line = icons.CircleAlert, t.Danger, st.Err
			}
			where := claudeWhere(st, "from the path below")
			about := ui.Div().Column().Gap(2).Grow(1).MinWidth(ui.Px(0)).
				Child(ui.Text(line).FontSize(13).Medium().TextColor(t.Text).Truncate()).
				Child(caption(ctx, where).TruncateHead())
			row := ui.Div().Row().Align(ui.Center).Gap(space3).PaddingX(space4).PaddingY(space3).MinHeight(ui.Px(60)).
				Child(ui.Icon(icon).Size(16).Color(color))
			if isCompact(ctx) {
				// The button goes under the lines there, which need the row's width.
				row = row.Wrap()
				about = about.Basis(ui.Px(180))
			}
			claudeRow = row.Child(about).
				Child(ui.Button("Check again").Icon(icons.RefreshCw).Secondary().Small().OnClick(check))
		}
		input := func(in *ui.TextInputElement) *ui.TextInputElement { return in.Small().Width(ui.Px(280)) }
		appRow := func(name, what, found, example string, cmd *ui.Signal[string]) ui.Element {
			help, hint := appCommandHelp(what, found, example)
			return settingRow(ctx, name, help,
				input(ui.TextInput(cmd).Placeholder(hint).Label(name+" command")))
		}

		general := settingsPage(ctx, "General", "How Solo runs Claude Code, and the apps it opens threads in.",
			settingsSection(ctx, "Claude Code", "", nil,
				claudeRow,
				settingRow(ctx, "Path to claude", "Leave empty to find it on PATH.",
					input(ui.TextInput(claudePath).Placeholder("Find automatically").Label("Path to claude").Key("claude-path").
						OnSubmit(func(string) { check() })))),
			a.setupAgainSection(ctx, closeDialog),
			settingsSection(ctx, "Behavior", "", nil,
				settingRow(ctx, "Notifications", "Alerts when a thread needs you, fails or finishes, while Solo is in the background.",
					ui.Switch("Notifications", notifications)),
				settingRow(ctx, "Carry on after a restart", "Threads that were working when Solo closed pick up where they left off.",
					ui.Switch("Carry on after a restart", resume)),
				settingRow(ctx, "Show costs", "What each thread has cost so far, as Claude estimates it.",
					ui.Switch("Show costs", showCosts))),
			settingsSection(ctx, "Apps", "", nil,
				appRow("Editor", "Opens a thread's folder.", detected[0], "code {path}", editorCmd),
				appRow("Terminal", "Opens a terminal in a thread's folder.", detected[1], "ptyxis --working-directory {path}", terminalCmd)),
			settingsSection(ctx, "About", "", nil, a.versionRows(ctx)...))

		// Repositories: the folders to search, what the search found, and folders outside git.
		var folderRows []ui.Element
		for _, f := range folders.Get() {
			folder := f
			folderRows = append(folderRows, ui.Div().Row().Align(ui.Center).Gap(space3).PaddingLeft(space4).PaddingRight(space3).Height(ui.Px(48)).
				Child(ui.Icon(icons.Folder).Size(15).Color(t.TextMuted)).
				Child(ui.Text(folder).FontSize(13).Medium().TruncateHead().Grow(1).MinWidth(ui.Px(0))).
				Child(ui.IconButton(icons.X).Ghost().Small().Label("Remove "+folder).Tooltip("Stop searching here").OnClick(func() {
					folders.Set(slices.DeleteFunc(slices.Clone(folders.Peek()), func(s string) bool { return s == folder }))
				})))
		}
		if len(folderRows) == 0 {
			folderRows = append(folderRows, ui.Div().PaddingX(space4).PaddingY(space3).Child(caption(ctx, "No folders yet. Add the folder that holds your projects.")))
		}
		folderRows = append(folderRows, ui.Div().Row().Align(ui.Center).Gap(space2).PaddingX(space4).PaddingY(space3).
			Child(ui.TextInput(newFolder).Placeholder("Add a folder path, such as ~/projects").Label("Folder to add").Small().
				Grow(1).Key("new-folder").OnSubmit(func(string) { add() })).
			Child(ui.Button("Add").Secondary().Small().Disabled(strings.TrimSpace(newFolder.Get()) == "").OnClick(add)).
			Child(ui.Button("Choose…").Icon(icons.FolderOpen).Secondary().Small().Label("Choose a folder").OnClick(pick)))
		var found ui.Element
		if repos := a.repos.Get(); len(repos) > 0 {
			parent := filepath.Dir(repos[0])
			for _, r := range repos {
				if filepath.Dir(r) != parent {
					parent = ""
				}
			}
			var rows []ui.Element
			for _, r := range repos {
				row := ui.Div().Row().Align(ui.Center).Gap(space3).PaddingX(space4).Height(ui.Px(42)).
					Child(ui.Icon(icons.FolderGit2).Size(15).Color(t.TextMuted)).
					Child(ui.Text(filepath.Base(r)).FontSize(13).Medium())
				if parent == "" {
					row = row.Child(caption(ctx, tildePath(filepath.Dir(r))).TruncateHead().Grow(1).MinWidth(ui.Px(0)))
				}
				rows = append(rows, row)
			}
			title := fmt.Sprintf("Found %d repositories", len(repos))
			var side ui.Element
			if parent != "" {
				side = caption(ctx, "in "+tildePath(parent)).TruncateHead()
			}
			found = settingsSection(ctx, title, "", side, rows...)
		}
		var plain ui.Element
		if p := a.plain.Get(); len(p) > 0 {
			plain = a.plainFolders(ctx, p)
		}
		reposTab := settingsPage(ctx, "Repositories", "Solo looks for git repositories up to three folders deep in these folders.",
			settingsSection(ctx, "Folders to search", "", nil, folderRows...),
			found,
			plain)

		models := claude.Data.Models
		pickers := func(name string, model, effort *ui.Signal[string]) ui.Element {
			return ui.Div().Row().Gap(space2).
				Child(ui.Select(model, modelChoices(models, model.Get())...).Width(ui.Px(modelPickW)).Label(name + " model")).
				Child(ui.Select(effort, effortChoices(models, model.Get(), effort.Get())...).Width(ui.Px(effortPickW)).Label(name + " effort"))
		}
		// A helper's pickers stand alone, without the column labels of the Models page.
		helperPickers := func(name string, model, effort *ui.Signal[string]) ui.Element {
			efforts := effortChoices(models, model.Get(), effort.Get())
			for i := range efforts {
				if l, ok := strings.CutSuffix(efforts[i].Label, " (Default)"); ok {
					efforts[i].Label = l + " effort (Default)"
				} else {
					efforts[i].Label += " effort"
				}
			}
			return ui.Div().Row().Gap(space2).
				Child(ui.Select(model, modelChoices(models, model.Get())...).Width(ui.Px(modelPickW)).Label(name + " model")).
				Child(ui.Select(effort, efforts...).Width(ui.Px(effortPickW + 30)).Label(name + " effort"))
		}
		// A card review's model may be Solo's, whatever Solo's is at the time.
		cardPickers := func(name string, model, effort *ui.Signal[string]) ui.Element {
			choices := append([]ui.Option[string]{{Value: "", Label: "Same as Solo"}}, modelChoices(models, model.Get())...)
			efforts := effortChoices(models, cmp.Or(model.Get(), orchModel.Get()), effort.Get())
			if model.Get() == "" {
				for i := range efforts {
					if efforts[i].Value == "" {
						efforts[i].Label = "Solo's"
					}
				}
			}
			return ui.Div().Row().Gap(space2).
				Child(ui.Select(model, choices...).Width(ui.Px(modelPickW)).Label(name + " model")).
				Child(ui.Select(effort, efforts...).Width(ui.Px(effortPickW)).Label(name + " effort"))
		}
		modelsTab := settingsPage(ctx, "Models", "Effort is how long a model thinks before it acts; the level marked Default is the one Claude picks itself. Changes apply to new sessions.",
			settingsSection(ctx, "Agents", "", pickerHeads(ctx),
				settingRow(ctx, "Solo", "The assistant you chat with. It makes cards, answers about them and steers them when you ask.", pickers("Solo", orchModel, orchEffort)),
				settingRow(ctx, "Builders", "The agent on each card, one per task. You or Solo can name another model for a card.", pickers("Builders", workerModel, workerEffort)),
				settingRow(ctx, "Reviewer", "Reviews a card's work when you press Review: a fresh session that reads the diff, never the builder's conversation. Its findings go to the card. The Review button's menu picks another model for one review.", cardPickers("Reviewer", reviewModel, reviewEffort))),
			settingsSection(ctx, "Review prompt", "", nil,
				promptBlock(ctx, "Reviewer prompt", "reviewer", reviewPrompt, core.DefaultCardReviewerPrompt)),
			settingsSection(ctx, "Long conversations", "", nil,
				settingRow(ctx, "Fresh session for Solo after", "Solo moves to a new Claude session at this much context, with a recap and its memory; your chat stays whole. Longer keeps more detail, but every message uses more of your plan.",
					ui.Select(soloSession,
						ui.Option[string]{Value: "60000", Label: "60k tokens"},
						ui.Option[string]{Value: "0", Label: "120k tokens"},
						ui.Option[string]{Value: "250000", Label: "250k tokens"},
						ui.Option[string]{Value: "-1", Label: "Never"}).Width(ui.Px(modelPickW)).Label("Fresh session after"))),
			settingsSection(ctx, "Helpers", "", nil,
				settingRow(ctx, "Branch names and pull request text", "Small models that apply your rules, each set on its page.",
					ui.Div().Row().Gap(space2).
						Child(ui.Button("Branches and commits").IconEnd(icons.ArrowRight).Ghost().Small().OnClick(func() { tab.Set("branches") })).
						Child(ui.Button("Pull requests").IconEnd(icons.ArrowRight).Ghost().Small().OnClick(func() { tab.Set("prs") })))))

		branchesTab := settingsPage(ctx, "Branches and commits", "How Solo names the branch each thread works on, and how threads write their commits.",
			settingsSection(ctx, "Naming", "", nil,
				settingBlock(ctx, "How to name branches", "In your words: a prefix, a ticket format, a length. Leave empty to name branches solo/<title>.",
					ui.TextArea(branchRules).Placeholder("For example: feature/<ticket>-<short-summary>, lowercase, hyphens, under 50 characters. Use fix/ for bug fixes.").
						Label("Branch naming rules").MinRows(1).MaxHeight(ui.Px(140)).Width(ui.Full).Key("branch-rules")),
				settingRow(ctx, "Model", "Applies the rules. A small, fast model is enough.", helperPickers("Branch names", namingModel, namingEffort))),
			a.repoRulesEditor(ctx, repoRules),
			settingsSection(ctx, "Commits", "", nil,
				settingBlock(ctx, "How to write commit messages", "Every thread follows this for each commit it makes. Leave empty for Conventional Commits.",
					ui.TextArea(commitRules).Placeholder("For example: start with the ticket, like OW-123: Refresh tokens before they expire. Imperative mood, subject under 72 characters, a body that says why.").
						Label("Commit message rules").MinRows(1).MaxHeight(ui.Px(140)).Width(ui.Full).Key("commit-rules"))))

		// Description rules matter only when pull requests get a description.
		var prDescBlock ui.Element
		if prDescribe.Get() {
			prDescBlock = settingBlock(ctx, "How to write descriptions", "Leave empty for what changed and why, then a short list of the main changes.",
				ui.TextArea(prDescRules).Placeholder("For example: Markdown with Summary, Changes and Testing sections. Link the ticket, like Closes OW-123. No screenshots.").
					Label("Pull request description rules").MinRows(1).MaxHeight(ui.Px(140)).Width(ui.Full).Key("pr-desc-rules"))
		}

		// The time skills may take matters only with a skill chosen.
		var prSkillTime ui.Element
		if len(prSkills.Get()) > 0 {
			prSkillTime = settingRow(ctx, "Time for skills", "Past it, the pull request opens with the thread's summary instead.",
				ui.Select(prSkillMinutes, prSkillMinuteChoices(prSkillMinutes.Get())...).Width(ui.Px(modelPickW)).Label("Time for skills"))
		}

		prsTab := settingsPage(ctx, "Pull requests", "Solo pushes a thread's branch and opens a pull request (GitHub, with gh) or merge request (GitLab, with glab). Repositories without a remote merge locally.",
			settingsSection(ctx, "Title and description", "", nil,
				settingRow(ctx, "Write a description", "Off: pull requests get a title only.", ui.Switch("Write a description", prDescribe)),
				settingBlock(ctx, "How to write titles", "Leave empty for a short, specific title in the imperative mood.",
					ui.TextArea(prTitleRules).Placeholder("For example: Conventional Commit style with the ticket, like feat(auth): OW-123 refresh tokens before they expire. Under 70 characters.").
						Label("Pull request title rules").MinRows(1).MaxHeight(ui.Px(140)).Width(ui.Full).Key("pr-title-rules")),
				prDescBlock,
				settingBlock(ctx, "Skills to follow", "Claude Code skills that write the text, with any rules above. With a skill chosen, a Claude Code agent loads it in the branch's worktree and runs its scripts, which can take a few minutes; it doesn't change the worktree.",
					ui.Component(func(ctx *ui.Context) ui.Element { return a.prSkillsPicker(ctx, prSkills) }).Key("pr-skills")),
				prSkillTime,
				settingRow(ctx, "Model", "Applies the rules to the thread's commits, changes and summary.", helperPickers("Pull request text", prModel, prEffort))),
			settingsSection(ctx, "Merging", "", nil,
				settingRow(ctx, "Auto-merge", "Merge once required checks and reviews pass, with the forge's auto-merge.", ui.Switch("Auto-merge", autoMerge)),
				settingRow(ctx, "Merge method", "How the branch lands on its base.", ui.Select(mergeMethod, mergeMethods...).Width(ui.Px(180)).Label("Merge method")),
				settingRow(ctx, "When checks fail or conflict", "Solo can send failed checks or merge conflicts to the thread to fix.", ui.Select(onFail, onChecksFail...).Width(ui.Px(180)).Label("When checks fail or conflict"))))

		var page ui.Element
		switch tab.Get() {
		case "repos":
			page = reposTab
		case "models":
			page = modelsTab
		case "branches", "git":
			page = branchesTab
		case "prs":
			page = prsTab
		case "remote":
			if page = a.remotePage(ctx); page == nil {
				page = general
			}
		case "secrets":
			if page = a.secretsPage(ctx); page == nil {
				page = general
			}
		case "history":
			page = settingsPage(ctx, "History", "Restoring a thread puts it back in your list with its worktree, so you can keep talking to it.",
				a.historyList(ctx))
		default:
			page = general
		}
		// One height for every page, so the dialog doesn't move between them: the tallest page's, or what
		// the window allows beside the title and footer. A longer page scrolls.
		winW, winH := ctx.WindowSize()
		bodyH := min(max(winH-220, 360), 660)
		body := ui.Div().Row().Width(ui.Full).Height(ui.Px(bodyH)).Gap(space6).
			Child(settingsNav(ctx, tab, a.Remote != nil, a.secretsBackend() != nil)).
			Child(ui.Div().Column().Grow(1).MinWidth(ui.Px(0)).ScrollY().PaddingRight(space4).PaddingBottom(space6).
				Key("settings-page-" + tab.Get()).
				Child(page))
		width := ui.Px(900)
		if isCompact(ctx) {
			// A narrow window gives Settings nearly all of itself: the pages' names across the top, and the
			// page under them.
			width = ui.Px(max(winW-2*space2, 280))
			body = ui.Div().Column().Width(ui.Full).Height(ui.Px(max(winH-200, 240))).Gap(space3).
				Child(settingsNav(ctx, tab, a.Remote != nil, a.secretsBackend() != nil)).
				Child(ui.Div().Column().Grow(1).MinHeight(ui.Px(0)).ScrollY().PaddingBottom(space4).
					Key("settings-page-" + tab.Get()).
					Child(page))
		}

		status := "Changes save as you make them"
		switch saved.Get() {
		case "saving":
			status = "Saving…"
		case "saved":
			status = "Saved"
		}
		doneFocus := ui.Local(ctx, "done-focus", ui.NewFocusHandle()).Peek()
		done := ui.Button("Done").Secondary().Key("settings-done").FocusHandle(doneFocus).OnClick(closeDialog)
		return ui.Modal("Settings", body).Width(width).MaxWidth(width).CloseButton(true).InitialFocus(doneFocus).
			Footer(ui.Div().Row().Align(ui.Center).Gap(space1+2).Grow(1).
				Child(ui.Icon(icons.Check).Size(13).Color(t.TextSubtle)).
				Child(caption(ctx, status)), done).
			Default(done).
			OnClose(closeDialog).Key("settings")
	})
}

// openSettings opens Settings on a page.
func (a *App) openSettings(tab string) {
	a.settingsTab = tab
	a.settings.Set(true)
}

// historyList lists the threads the user marked done, newest first, each with Restore.
func (a *App) historyList(ctx *ui.Context) ui.Element {
	t := ctx.Theme()
	var done []core.ThreadView
	for _, th := range a.threads.Get() {
		if th.IsWorker && !th.DoneAt.IsZero() {
			done = append(done, th)
		}
	}
	if len(done) == 0 {
		return settingsSection(ctx, "Done and discarded", "", nil,
			ui.Div().PaddingX(space4).PaddingY(space3).Child(caption(ctx, "Nothing yet. Threads you mark done show up here.")))
	}
	slices.SortFunc(done, func(x, y core.ThreadView) int { return y.DoneAt.Compare(x.DoneAt) })
	rows := make([]ui.Element, 0, len(done))
	for _, th := range done {
		id := th.ID
		var mark ui.Element = statusMark(ctx, shownStatus(th))
		if th.Status == core.StatusDiscarded {
			mark = ui.Div().Tooltip("Discarded").Child(ui.Icon(icons.Trash).Size(15).Color(t.TextSubtle))
		}
		rows = append(rows, ui.Div().Row().Align(ui.Center).Gap(space3).PaddingX(space4).PaddingY(space3).
			Child(mark).
			Child(ui.Div().Column().Gap(2).Grow(1).MinWidth(ui.Px(0)).
				Child(ui.Text(th.Title).FontSize(13).Medium().TextColor(t.Text).Truncate()).
				Child(caption(ctx, repoLabel(th)+" · "+statusLabel(th)+" "+doneAgo(th.DoneAt, a.now())).Truncate())).
			Child(ui.Div().Shrink(0).Child(ui.Button("Restore").Icon(icons.RotateCcw).Secondary().Small().
				Tooltip("Back to your list").OnClick(func() { a.restore(id) }))))
	}
	return settingsSection(ctx, "Done and discarded", "", nil, rows...)
}

// confirmDialog asks before a destructive action.
func (a *App) confirmDialog(ctx *ui.Context) ui.Element {
	c := a.confirm.Get()
	if c == nil {
		return nil
	}
	do := ui.Button(c.action).Danger()
	if c.safe {
		do = ui.Button(c.action).Primary()
	}
	do = do.OnClick(func() {
		a.confirm.Set(nil)
		c.run()
	})
	winW, _ := ctx.WindowSize()
	return ui.Modal(c.title, ui.Div().Width(ui.Full).Child(muted(ctx, c.body))).Width(ui.Px(min(460, winW-2*space2))).
		Footer(ui.Button("Cancel").Secondary().OnClick(func() { a.confirm.Set(nil) }), do).
		OnClose(func() { a.confirm.Set(nil) }).Key("confirm")
}

// doneAgo says how long before now (App.now) a thread was marked done, after its status: "Merged 20h ago".
func doneAgo(t, now time.Time) string {
	if s := shortAgo(t, now); s != "now" {
		return s + " ago"
	}
	return "just now"
}

// tildePath writes a path in the home folder as ~/…, the way folders are shown.
func tildePath(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" || p == "" {
		return p
	}
	if p == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(p, home+string(filepath.Separator)); ok {
		return "~" + string(filepath.Separator) + rest
	}
	return p
}

// plainFolders lists the folders Solo found that aren't in git, each with a button that puts it in
// git so threads get their own copy and a diff.
func (a *App) plainFolders(ctx *ui.Context, plain []string) ui.Element {
	t := ctx.Theme()
	busy := ui.Local(ctx, "init-busy", "")
	rows := make([]ui.Element, 0, len(plain))
	parent := filepath.Dir(plain[0])
	for _, p := range plain {
		if filepath.Dir(p) != parent {
			parent = ""
		}
	}
	help := "Threads work in these directly, with no copy of their own or diff. Put in git adds a .gitignore if there's none and commits what's there."
	if parent != "" {
		help = "Folders in " + tildePath(parent) + " without git. " + help
	}
	for _, p := range plain {
		dir := p
		name := filepath.Base(dir)
		btn := ui.Button("Put in git").Icon(icons.GitBranchPlus).Secondary().Small().Label("Put " + name + " in git").
			Tooltip("Runs git init in " + tildePath(dir))
		if busy.Get() == dir {
			btn = btn.Loading(true)
		} else if busy.Get() != "" {
			btn = btn.Disabled(true)
		} else {
			btn = btn.OnClick(func() {
				busy.Set(dir)
				go func() {
					_, err := a.b.InitRepo(context.Background(), dir)
					a.onUI(func() {
						busy.Set("")
						if err != nil {
							a.notify(ui.ToastError, "Couldn't put "+name+" in git", err.Error())
							return
						}
						a.notify(ui.ToastSuccess, name+" is in git now", "Threads can work in it.")
						a.plain.Set(a.b.PlainFolders())
						a.repos.Set(a.b.RepoPaths())
					})
				}()
			})
		}
		row := ui.Div().Row().Align(ui.Center).Gap(space3).PaddingX(space4).Height(ui.Px(48)).
			Child(ui.Icon(icons.FolderX).Size(15).Color(t.TextMuted)).
			Child(ui.Text(name).FontSize(13).Medium())
		if parent == "" {
			row = row.Child(caption(ctx, tildePath(filepath.Dir(dir))).TruncateHead())
		}
		rows = append(rows, row.Child(ui.Div().Grow(1)).Child(btn))
	}
	return settingsSection(ctx, "Not in git", help, nil, rows...)
}

// prSkillMinuteChoices are the times the PR text skills may take, as Settings.PRSkillMinutes values ("0"
// the default), with the one stored if it is another.
func prSkillMinuteChoices(current string) []ui.Option[string] {
	var out []ui.Option[string]
	for _, m := range []int{2, core.PRSkillMinutesDefault, 10, 15, core.PRSkillMinutesMax} {
		v := fmt.Sprint(m)
		if m == core.PRSkillMinutesDefault {
			v = "0"
		}
		out = append(out, ui.Option[string]{Value: v, Label: fmt.Sprintf("%d minutes", m)})
	}
	if !slices.ContainsFunc(out, func(o ui.Option[string]) bool { return o.Value == current }) {
		if m, err := strconv.Atoi(current); err == nil && m >= core.PRSkillMinutesMin && m <= core.PRSkillMinutesMax {
			label := fmt.Sprintf("%d minutes", m)
			if m == 1 {
				label = "1 minute"
			}
			out = append(out, ui.Option[string]{Value: current, Label: label})
			slices.SortFunc(out, func(a, b ui.Option[string]) int { return minutesOf(a.Value) - minutesOf(b.Value) })
		}
	}
	return out
}

// minutesOf is a prSkillMinuteChoices value in minutes.
func minutesOf(v string) int {
	m, _ := strconv.Atoi(v)
	return cmp.Or(m, core.PRSkillMinutesDefault)
}

// customPrompt is what a prompt setting saves: "" for the default (or nothing), so the default can
// improve later, else the user's text.
func customPrompt(text, def string) string {
	text = strings.TrimSpace(text)
	if text == "" || text == strings.TrimSpace(def) {
		return ""
	}
	return text
}

// promptBlock edits a board card lead's prompt, starting from the default, with a way back to it.
func promptBlock(ctx *ui.Context, title, role string, text *ui.Signal[string], def string) ui.Element {
	help := "What the " + role + " is told. Whatever it says, it reports its findings with its review tool, and they go to the card. Changes apply to the next review."
	area := ui.TextArea(text).Label(title).MinRows(6).MaxHeight(ui.Px(320)).Width(ui.Full).Key("card-" + role + "-prompt")
	control := ui.Div().Column().Gap(space2).Child(area)
	if customPrompt(text.Get(), def) != "" {
		control = control.Child(ui.Div().Row().Align(ui.Center).Gap(space2).
			Child(caption(ctx, "Edited")).
			Child(ui.Button("Reset to default").Icon(icons.RotateCcw).Ghost().Small().Key("card-" + role + "-prompt-reset").
				OnClick(func() { text.Set(def) })))
	}
	return settingBlock(ctx, title, help, control)
}
