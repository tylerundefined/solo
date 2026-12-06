package gui

// The open card: a board card opened over the board, beside its own column. It covers the columns to
// the right of the one the card was in when it opened (from Done, the last, those to its left), and
// stays there while the card moves, so it doesn't jump as the user reads. It is the card's builder's
// conversation, with its changes a tab away, and the actions the card takes: Review (a fresh session
// reviews the work, on the reviewer model in Settings or one picked for this review) and Stop while it
// works, besides landing it.

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/tyler-builds/jamb/icons"
	"github.com/tyler-builds/jamb/ui"

	"github.com/tyler-builds/solo/internal/core"
)

// openCard opens a card over the board, beside the column it is in now.
func (a *App) openCard(id string) {
	col := colWorking
	if th, ok := a.thread(id); ok {
		col = boardColumn(th)
	}
	a.openCol.Set(col)
	a.openThread(id, "conversation")
}

// isCard reports whether a thread is a board card: every worker is.
func isCard(th core.ThreadView) bool { return th.IsWorker }

// builderModel names the model and effort a card's builder runs on where they aren't Settings' (the user
// named them for the card), such as "Fable, high effort", or "".
func builderModel(th core.ThreadView, s core.Settings) string {
	var out []string
	if m := cmp.Or(th.Model, s.WorkerModel); m != s.WorkerModel {
		out = append(out, modelName(m))
	}
	if e := th.Effort; e != "" && e != s.WorkerEffort {
		if len(out) == 0 {
			e = strings.ToUpper(e[:1]) + e[1:]
		}
		out = append(out, e+" effort")
	}
	return strings.Join(out, ", ")
}

// modelName is a model as people say it: Fable for fable, Opus 5.5 for claude-opus-5-5. Other IDs
// show as they are.
func modelName(m string) string {
	rest, ok := strings.CutPrefix(m, "claude-")
	if !ok {
		if m == "" || strings.ContainsAny(m, ".-:") {
			return m
		}
		return strings.ToUpper(m[:1]) + m[1:]
	}
	words := strings.Split(rest, "-")
	if words[0] == "" || strings.Trim(words[0], "abcdefghijklmnopqrstuvwxyz") != "" {
		return m
	}
	var version []string
	for _, w := range words[1:] {
		if w == "" || len(w) > 2 || strings.Trim(w, "0123456789") != "" {
			return m // a dated or unusual ID
		}
		version = append(version, w)
	}
	name := strings.ToUpper(words[0][:1]) + words[0][1:]
	if len(version) > 0 {
		name += " " + strings.Join(version, ".")
	}
	return name
}

// reviewModels are the models the Review button's menu offers for one review, besides the default.
var reviewModels = []string{"opus", "fable", "sonnet", "haiku"}

// reviewModel is the reviewer model in Settings, as people say it.
func reviewModel(s core.Settings) string {
	m, _ := s.CardModel(core.CardReviewer)
	return modelName(m)
}

// canReview reports whether a card's work can be reviewed now: it has finished its turn, and has work.
func canReview(th core.ThreadView) bool {
	return isCard(th) && th.Card != nil && th.Card.Reviewer == "" && !th.InTurn && !core.Active(th.Status) &&
		th.Status != core.StatusQueued && th.DoneAt.IsZero() && !core.Finished(th.Status) && (th.HasWorktree || th.InPlace)
}

// cardWorking reports whether something works on a card: its builder, or a review.
func cardWorking(th core.ThreadView) bool {
	return th.InTurn || len(th.Background) > 0 || (th.Card != nil && th.Card.Reviewer != "") ||
		th.Status == core.StatusStarting || th.Status == core.StatusQueued
}

// reviewButton is the card's Review split button, like the landing ones: Review on the reviewer model in
// Settings, and a menu of others for this one review.
func (a *App) reviewButton(ctx *ui.Context, th core.ThreadView) ui.Element {
	id := th.ID
	review := func(model string) {
		a.runBusy(id, "Starting the review", func(ctx context.Context) error { return a.b.ReviewCard(ctx, id, model) })
	}
	def := reviewModel(a.cfg.Get())
	label := "Review"
	if th.Card != nil && slices.ContainsFunc(th.Card.Steps, func(s core.CardStep) bool { return strings.Contains(s.Text, " review: ") }) {
		label = "Review again"
	}
	return ui.SplitButton(label, func() { review("") }, func() []ui.MenuItem {
		var items []ui.MenuItem
		for _, m := range reviewModels {
			if modelName(m) == def {
				continue
			}
			model := m
			items = append(items, ui.MenuItem{Label: "Review with " + modelName(m), OnClick: func() { review(model) }})
		}
		return items
	}).Icon(icons.ScanSearch).Small().Secondary().Key("card-review").
		Tooltip(fmt.Sprintf("A fresh session on %s reviews the diff; its findings go to this card", def))
}

// stopButton stops what works on a card: a review, and its builder.
func (a *App) stopButton(th core.ThreadView) ui.Element {
	id := th.ID
	return ui.Button("Stop").Icon(icons.Square).Small().Secondary().Key("card-stop").
		Tooltip("Stop what works on this card").
		OnClick(func() { a.run("Stopping", func(ctx context.Context) error { return a.b.StopCard(ctx, id) }) })
}

// cardActions are an open card's own actions, before its landing ones: Stop while something works on
// it, else Review when there is work to review.
func (a *App) cardActions(ctx *ui.Context, th core.ThreadView) []ui.Element {
	if !isCard(th) || th.Card == nil {
		return nil
	}
	switch {
	case cardWorking(th) && (th.InTurn || len(th.Background) > 0 || th.Card.Reviewer != "" || th.Status == core.StatusWaiting):
		return []ui.Element{a.stopButton(th)}
	case canReview(th):
		return []ui.Element{a.reviewButton(ctx, th)}
	}
	return nil
}

// reviewView is a review of a card's work in its transcript: who reviewed it, and each finding with
// its severity and place. It sits in line with the messages, as a conversation's other cards do.
func reviewView(ctx *ui.Context, d core.ReviewData) ui.Element {
	t := ctx.Theme()
	c := reviewColor(t)
	head := ui.Div().Row().Wrap().Align(ui.Center).Gap(space2).
		Child(ui.Icon(icons.ScanSearch).Size(14).Color(c)).
		Child(ui.Text("Code review").FontSize(13).Semibold()).
		Child(ui.Text(cmp.Or(d.Model, "Review")).FontSize(12).TextColor(t.TextMuted))
	switch {
	case d.Error != "":
		head = head.Child(ui.Text(d.Error).FontSize(12).TextColor(t.Warning))
	case len(d.Findings) == 0:
		head = head.Child(ui.Text("Nothing to fix").FontSize(12).TextColor(t.Success))
	default:
		head = head.Child(ui.Text(plural(len(d.Findings), "finding")).FontSize(12).TextColor(t.TextMuted))
	}
	box := ui.Div().Column().Gap(space2).Padding(cardPad).MarginX(-cardBleed).Radius(radiusL).
		Background(t.Surface).Border(1, t.BorderStrong).Child(head)
	for _, f := range d.Findings {
		sev, sc := "Nit", t.TextSubtle
		switch f.Severity {
		case core.ReviewMust:
			sev, sc = "Must fix", t.Danger
		case core.ReviewShould:
			sev, sc = "Should fix", t.Warning
		}
		where := f.File
		if where != "" && f.Line > 0 {
			where += fmt.Sprintf(":%d", f.Line)
		}
		text := ui.Div().Column().Gap(2).Grow(1).MinWidth(ui.Px(0))
		if where != "" {
			text = text.Child(ui.Text(where).Mono().FontSize(12).TextColor(t.TextMuted).Truncate())
		}
		text = text.Child(ui.Text(f.Text).FontSize(13).Selectable())
		box = box.Child(ui.Div().Row().Align(ui.Start).Gap(space2).PaddingTop(space2).BorderEdges(ui.Edges{Top: 1}, t.Border).
			Child(ui.Div().Width(ui.Px(72)).Shrink(0).PaddingTop(2).
				Child(ui.Text(sev).FontSize(11).Semibold().TextColor(sc).NoWrap())).
			Child(text))
	}
	return box
}

// reviewColor is a review's color: the brand's.
func reviewColor(t *ui.Theme) ui.Color { return ui.Hex(pal(t).brand) }

// cardPanel is the open card on the board, in place of the columns it covers, at least minW wide, or
// nil.
func (a *App) cardPanel(ctx *ui.Context, minW float32) ui.Element {
	id := a.openID.Get()
	th, ok := a.thread(id)
	if id == "" || !ok || !isCard(th) {
		return nil
	}
	t := ctx.Theme()
	return ui.Div().Column().Grow(1).Basis(ui.Px(0)).MinWidth(ui.Px(minW)).MaxWidth(ui.Px(cardPanelMax)).Height(ui.Full).
		Radius(radiusL).Border(1, t.Border).Background(t.Background).ClipContent().
		Key("card-panel").Label(th.Title).
		Child(ui.Component(a.threadPanel))
}
