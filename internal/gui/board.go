package gui

// The board: the cards (every worker thread is one) in three columns beside Solo's chat. A card's column
// is kept on the card (core.CardState.Column) and changes only when its thread does, so the agents move
// the cards, not the user. Each column is whose move it is:
//
//   - Working: an agent's: the builder or a review is at it
//   - Your turn: the user's: it finished, asked something, failed, was stopped, or its pull request
//     conflicts or failed its checks
//   - Landing: someone else's, or no one's: a pull request open until it merges (core's Waiting), and
//     under them, small, the cards merged, marked done or discarded lately (core's Done)
//
// A card says what it did, oldest first (its steps: the builder's finished todos and what Solo saw
// happen), with the newest step coloured: what it is doing now while it works. Clicking a card opens it
// over the columns beside it (cardview.go).

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/tyler-builds/jamb/access"
	"github.com/tyler-builds/jamb/icons"
	"github.com/tyler-builds/jamb/input"
	"github.com/tyler-builds/jamb/ui"

	"github.com/tyler-builds/solo/internal/core"
	"github.com/tyler-builds/solo/internal/forge"
)

// A card's column: core's.
const (
	colWorking = core.CardColWorking
	colYou     = core.CardColYou
	colWaiting = core.CardColWaiting
	colDone    = core.CardColDone
)

// colLanding is the board's last column, which holds core's Waiting and Done: the cards on their way
// in, and under them the ones that landed.
const colLanding = "landing"

var boardColumns = []struct{ key, title, empty string }{
	{colWorking, "Working", "Nothing running."},
	{colYou, "Your turn", "Nothing needs you."},
	{colLanding, "Landing", "Nothing on its way in."},
}

// boardLane is the board column a card's column shows in.
func boardLane(col string) string {
	if col == colWaiting || col == colDone {
		return colLanding
	}
	return col
}

const (
	boardColMin  = 220 // a column's narrowest; narrower boards scroll sideways
	boardGap     = space2
	boardPad     = space2
	boardDoneMax = 30 // the Done column shows at most this many
	// boardScrollGutter keeps the cards clear of a column's scrollbar, which jamb draws over the
	// content: it is as wide as the scrollbar's track.
	boardScrollGutter = 12
	cardStepsShown    = 4 // the newest steps a card shows; "+N earlier" counts the rest
)

// boardDoneFor is how long a finished thread stays in the Done column.
var boardDoneFor = 3 * 24 * time.Hour

// boardColumn is the column a card is in: its card's, or for a thread without one (a sample's), what its
// status says.
func boardColumn(th core.ThreadView) string {
	if th.Card != nil && th.Card.Column != "" {
		return th.Card.Column
	}
	switch {
	case core.Finished(th.Status) || !th.DoneAt.IsZero():
		return colDone
	case th.Status == core.StatusWaiting || th.Status == core.StatusFailed || th.Status == core.StatusInterrupted:
		return colYou
	case th.InTurn || core.Active(th.Status) || th.Status == core.StatusQueued:
		return colWorking
	case len(openPRs(th)) > 0:
		for _, pr := range openPRs(th) {
			if pr.Conflicts || pr.Checks == forge.ChecksFailing {
				return colYou // its pull request needs the user
			}
		}
		return colWaiting
	}
	return colYou
}

// columnIndex is the place on the board of the column a card's column shows in, from 0.
func columnIndex(col string) int {
	for i, c := range boardColumns {
		if c.key == boardLane(col) {
			return i
		}
	}
	return 0
}

// cardPRs are a thread's open pull requests: its parts', or the one on the thread.
func cardPRs(th core.ThreadView) []*forge.PR {
	if open := openPRs(th); len(open) > 0 {
		return open
	}
	if th.PR != nil && th.PR.State == forge.StateOpen {
		return []*forge.PR{th.PR}
	}
	return nil
}

// boardView is the board: its columns, and the open card over the ones beside its own.
func (a *App) boardView(ctx *ui.Context) ui.Element {
	t := ctx.Theme()
	cols := map[string][]core.ThreadView{}
	running := false
	now := a.now()
	cfg := a.cfg.Get()
	for _, th := range a.threads.Get() {
		if !th.IsWorker {
			continue
		}
		col := boardColumn(th)
		if col == colDone && (now.Sub(doneAt(th)) > boardDoneFor || clearedFromBoard(cfg, th)) {
			continue
		}
		cols[col] = append(cols[col], th)
		running = running || cardWorking(th)
	}
	ticking(ctx, running) // elapsed times tick while anything works
	for k, list := range cols {
		switch k {
		case colDone:
			slices.SortStableFunc(list, func(x, y core.ThreadView) int { return doneAt(y).Compare(doneAt(x)) })
			if len(list) > boardDoneMax {
				list = list[:boardDoneMax]
			}
		default:
			slices.SortStableFunc(list, func(x, y core.ThreadView) int { return movedAt(y).Compare(movedAt(x)) })
		}
		cols[k] = list
	}

	compact := isCompact(ctx)
	if compact {
		board := ui.Div().Column().Gap(space4).Padding(space3)
		for _, c := range boardColumns {
			board = board.Child(a.boardColumnView(ctx, c.key, c.title, c.empty, cols, true))
		}
		return ui.Div().Column().Size(ui.Full, ui.Full).Background(t.Background).ScrollY().Child(board)
	}
	board := ui.Div().Row().Gap(boardGap).Padding(boardPad).Height(ui.Full).MinWidth(ui.Px(0)).Align(ui.Stretch)
	// An open card takes the place of the columns right of the one it opened beside (from the last,
	// those left of it); the columns still shown narrow, to their least, so it has room.
	anchor := -1
	if th, ok := a.thread(a.openID.Get()); ok && isCard(th) {
		anchor = columnIndex(a.openCol.Get())
	}
	last := len(boardColumns) - 1
	colW, panelMin := a.openColumnWidth(anchor)
	panel := a.cardPanel(ctx, panelMin)
	placed := false
	for i, c := range boardColumns {
		if anchor >= 0 && ((anchor < last && i > anchor) || (anchor == last && i < anchor)) {
			if !placed {
				board, placed = board.Child(panel), true
			}
			continue
		}
		col := a.boardColumnView(ctx, c.key, c.title, c.empty, cols, false)
		if colW > 0 {
			col = col.Grow(0).Shrink(0).Basis(ui.Px(colW)).Width(ui.Px(colW)).MinWidth(ui.Px(colW))
		}
		board = board.Child(col)
	}
	return ui.Div().Column().Size(ui.Full, ui.Full).OnResize(func(w, _ float32) {
		if a.boardW.Peek() != w {
			a.boardW.Set(w)
		}
	}).Child(ui.Div().Column().Size(ui.Full, ui.Full).ScrollX().Child(board))
}

// cardPanelMin and cardPanelMax are the open card's narrowest and widest: the columns beside it give
// way to it down to their least, and take what it leaves past its widest. On a board too narrow for
// both, the columns go down to openColMin and the card to cardPanelLeast, so it all fits.
const (
	cardPanelMin   = 480
	cardPanelMax   = 600
	cardPanelLeast = 400
	openColMin     = 170
)

// openColumnWidth is the width of each column still shown beside a card that opened beside column
// anchor (their share of the board, less what the card needs, but no less than their least), and the
// card's narrowest. 0 (their share, as laid out) with no card open.
func (a *App) openColumnWidth(anchor int) (colW, panelMin float32) {
	if anchor < 0 {
		return 0, cardPanelMin
	}
	n := float32(len(boardColumns))
	shown := float32(anchor + 1)
	if anchor == len(boardColumns)-1 {
		shown = 1
	}
	w := a.boardW.Get()
	share := (w - 2*boardPad - (n-1)*boardGap) / n
	avail := w - 2*boardPad - shown*boardGap
	colW = max(share, (avail-cardPanelMax)/shown) // they widen past their share rather than leave the card too wide
	colW = min(colW, (avail-cardPanelMin)/shown)  // and narrow below it so the card has room
	if colW >= boardColMin {
		return colW, cardPanelMin
	}
	// Too narrow for both at their least: the columns give a little more, then the card does.
	colW = max((avail-cardPanelMin)/shown, openColMin)
	return colW, max(min(cardPanelMin, avail-shown*colW), cardPanelLeast)
}

// movedAt is when a card last changed column, as near as the view knows.
func movedAt(th core.ThreadView) time.Time {
	if th.Card != nil && !th.Card.Moved.At.IsZero() {
		return th.Card.Moved.At
	}
	return th.UpdatedAt
}

func (a *App) boardColumnView(ctx *ui.Context, key, title, empty string, cols map[string][]core.ThreadView, compact bool) *ui.DivElement {
	t := ctx.Theme()
	list := cols[key]
	var done []core.ThreadView
	if key == colLanding {
		list, done = cols[colWaiting], cols[colDone]
	}
	headColor := t.TextMuted
	if key == colYou && len(list) > 0 {
		headColor = t.Warning
	}
	head := ui.Div().Row().Align(ui.Center).Gap(6).PaddingLeft(space2).PaddingRight(space3).Height(ui.Px(30)).Shrink(0).
		Child(ui.Text(title).FontSize(12).Semibold().TextColor(headColor).NoWrap()).
		Child(ui.If(len(list) > 0, ui.Text(fmt.Sprint(len(list))).FontSize(12).TextColor(t.TextSubtle)))
	cards := ui.Div().Column().Gap(space2).PaddingBottom(space2)
	adding := a.adding.Get()
	if key == colWorking {
		for _, c := range adding {
			cards = cards.Child(a.addingCardView(ctx, c))
		}
	}
	for _, th := range list {
		cards = cards.Child(a.boardCard(ctx, th))
	}
	if len(list) == 0 && empty != "" && (key != colWorking || len(adding) == 0) {
		cards = cards.Child(ui.Div().PaddingX(space2).PaddingY(space3).Child(caption(ctx, empty)))
	}
	col := ui.Div().Column().Key("board-col-" + key).Label(title)
	if compact {
		col = col.Child(head).Child(cards)
		if len(done) > 0 {
			col = col.Child(a.doneList(ctx, done, false))
		}
		return col
	}
	// The cards scroll with a gutter on the right as wide as the scrollbar, so it never covers them;
	// the column has no right padding of its own, so they sit centred when nothing scrolls.
	col = col.Grow(1).Basis(ui.Px(0)).MinWidth(ui.Px(boardColMin)).Height(ui.Full).
		Radius(radiusL).Background(t.Panel).PaddingLeft(space1).
		Child(head).
		Child(ui.Div().Column().Grow(1).MinHeight(ui.Px(0)).ScrollY().Key("board-scroll-" + key).
			PaddingLeft(space2).PaddingRight(boardScrollGutter).Child(cards))
	if len(done) > 0 {
		// What landed sits at the column's foot, small, under what is on its way in.
		col = col.Child(a.doneList(ctx, done, true))
	}
	return col
}

// doneList is the foot of Landing: the cards that landed lately, a line each, with Clear.
func (a *App) doneList(ctx *ui.Context, done []core.ThreadView, scroll bool) ui.Element {
	t := ctx.Theme()
	head := ui.Div().Row().Align(ui.Center).Gap(6).PaddingLeft(space2).PaddingRight(space2).Height(ui.Px(28)).Shrink(0).
		Child(ui.Text("Done").FontSize(11).Semibold().TextColor(t.TextSubtle).NoWrap()).
		Child(ui.Text(fmt.Sprint(len(done))).FontSize(11).TextColor(t.TextSubtle)).
		Child(ui.Div().Grow(1)).
		Child(ui.Button("Clear").Small().Ghost().Key("board-done-clear").
			Tooltip("Clear the finished cards. They stay in Settings › History.").
			OnClick(a.clearDone))
	rows := ui.Div().Column().Gap(1)
	for _, th := range done {
		rows = rows.Child(a.doneCard(ctx, th))
	}
	box := ui.Div().Column().Shrink(0).Key("board-done").Label("Done").Child(head)
	if !scroll {
		return box.Child(rows)
	}
	return box.PaddingRight(space1).PaddingBottom(space1).BorderEdges(ui.Edges{Top: 1}, t.Border).
		Child(ui.Div().Column().MaxHeight(ui.Px(220)).ScrollY().PaddingRight(boardScrollGutter - space1).Child(rows))
}

// cardStep is a step a card shows, and whether it is the newest.
type cardStep struct {
	text   string
	newest bool
}

// cardSteps are the steps a card shows, oldest first, and how many earlier ones it leaves out. The
// newest is what it does now while it works (its todo in progress, or its step), else its last step.
func (a *App) cardSteps(th core.ThreadView) (steps []cardStep, earlier int) {
	var all []string
	if th.Card != nil {
		for _, s := range th.Card.Steps {
			all = append(all, s.Text)
		}
	}
	if now := a.cardNow(th); now != "" {
		all = append(all, now)
	}
	if len(all) > cardStepsShown {
		earlier, all = len(all)-cardStepsShown, all[len(all)-cardStepsShown:]
	}
	for i, s := range all {
		steps = append(steps, cardStep{text: s, newest: i == len(all)-1})
	}
	return steps, earlier
}

// cardNow is what a working card does now: its todo in progress, a review, the question it asks, or
// the step it is on; "" when it isn't working.
func (a *App) cardNow(th core.ThreadView) string {
	switch {
	case th.Status == core.StatusWaiting:
		if qs := a.pending.Get()[th.ID]; len(qs) > 0 && len(qs[0].Questions) > 0 {
			return "Asks: " + qs[0].Questions[0].Question
		}
		return "Asks you something"
	case th.Card != nil && th.Card.Now != "" && cardWorking(th):
		return th.Card.Now
	case th.Status == core.StatusQueued || th.Status == core.StatusStarting:
		return "Starting"
	case !cardWorking(th):
		return ""
	case th.Retry != "":
		return th.Retry
	case th.Status == core.StatusBackground:
		return a.activityLine(th)
	case th.Step != nil:
		return a.stepLabel(*th.Step)
	}
	return "Thinking"
}

// stepColor is the colour of a card's newest step: blue while it works, amber when it asks, red when it
// failed, else the text's.
func stepColor(t *ui.Theme, th core.ThreadView) ui.Color {
	switch {
	case th.Status == core.StatusWaiting:
		return t.Warning
	case cardWorking(th):
		return workingColor(t)
	case th.Status == core.StatusFailed || (th.Card != nil && (th.Card.Moved.Why == "Checks failed" || th.Card.Moved.Why == "Pull request conflicts")):
		return t.Danger
	}
	return t.Text
}

// boardCard is a card: its title, the steps it took, and where it works.
func (a *App) boardCard(ctx *ui.Context, th core.ThreadView) ui.Element {
	t := ctx.Theme()
	open := a.openID.Get() == th.ID
	when, whenColor := a.rowTime(ctx, th)
	collapsed := slices.Contains(a.cfg.Get().BoardCollapsed, th.ID)
	steps, earlier := a.cardSteps(th)

	card := ui.Div().Column().Gap(space1).Radius(radiusL).
		Border(1, t.Border).Background(t.Background).Cursor(ui.CursorPointer).
		Hover(ui.Style{BorderColor: t.BorderStrong}).
		Role(access.RoleButton).Label(th.Title).TabIndex(0).Key("card-" + th.ID).
		ContextMenu(func() []ui.MenuItem { return a.folderMenu(th) }).
		OnClick(func() { a.toggleCard(th.ID) }).
		OnKeyDown(func(e *ui.KeyEvent) {
			if e.Key == input.KeyEnter || e.Key == input.KeySpace {
				e.StopPropagation()
				a.toggleCard(th.ID)
			}
		})
	if open {
		card = card.Border(1, t.Accent)
	}

	// Collapsed or not, the top line is the chevron's height with everything centered in it, and the
	// card's top padding is the same, so the title and the chevron stay put as the card folds.
	line := a.foldSize(ctx)
	inLine := func(e ui.Element) ui.Element { return ui.Div().Height(ui.Px(line)).Center().Shrink(0).Child(e) }
	mark := statusMark(ctx, shownStatus(th)).Tooltip(statusLabel(th))
	if collapsed {
		// One line: the status, the title, the newest step, and the time.
		row := ui.Div().Row().Align(ui.Center).Gap(space2).Height(ui.Px(line)).MinWidth(ui.Px(0)).
			Child(mark).
			Child(ui.Text(th.Title).FontSize(13).Medium().Truncate().Shrink(1).MinWidth(ui.Px(40)).Key("card-title-" + th.ID))
		if n := len(steps); n > 0 {
			row = row.Child(ui.Text(steps[n-1].text).FontSize(11).TextColor(stepColor(t, th)).Truncate().Grow(1).MinWidth(ui.Px(0)))
		} else {
			row = row.Child(ui.Div().Grow(1))
		}
		return card.PaddingX(space3).PaddingY(cardTopPad).
			Child(row.
				Child(ui.Text(when).FontSize(11).TextColor(whenColor).NoWrap().Shrink(0)).
				Child(a.cardFold(ctx, th, true)))
	}

	// The title may take two lines: its first is centered in the top line, as when collapsed.
	top := ui.Div().Row().Align(ui.Start).Gap(space2).
		Child(inLine(mark)).
		Child(ui.Div().Grow(1).MinWidth(ui.Px(0)).PaddingTop((line - cardTitleLine) / 2).
			Child(ui.Text(th.Title).FontSize(13).Medium().MaxLines(2).MinWidth(ui.Px(0)).Key("card-title-" + th.ID))).
		Child(a.cardFold(ctx, th, false))

	body := ui.Div().Column().Gap(2).PaddingLeft(space4 + 2).MinWidth(ui.Px(0))
	if earlier > 0 {
		body = body.Child(ui.Text(fmt.Sprintf("+%d earlier", earlier)).FontSize(11).TextColor(t.TextSubtle))
	}
	for _, s := range steps {
		c, dotC := t.TextMuted, t.Border
		text := ui.Text(s.text).FontSize(12).Truncate().Grow(1).MinWidth(ui.Px(0))
		if s.newest {
			c = stepColor(t, th)
			dotC = c
			text = ui.Text(s.text).FontSize(12).MaxLines(2).Grow(1).MinWidth(ui.Px(0))
		}
		body = body.Child(ui.Div().Row().Align(ui.Start).Gap(6).MinWidth(ui.Px(0)).Key("card-step").
			Child(ui.Div().PaddingTop(6).Shrink(0).Child(dot(dotC, 4))).
			Child(text.TextColor(c)))
	}

	meta := []string{repoLabel(th)}
	if m := builderModel(th, a.cfg.Get()); m != "" {
		meta = append(meta, m)
	}
	if th.Changed > 0 {
		meta = append(meta, plural(th.Changed, "file"))
	}
	if prs := cardPRs(th); len(prs) == 1 {
		meta = append(meta, fmt.Sprintf("%s #%d", prs[0].Kind.Noun(), prs[0].Number))
	}
	metaRow := ui.Div().Row().Align(ui.Center).Gap(6).MinWidth(ui.Px(0)).
		Child(ui.Text(strings.Join(meta, " · ")).FontSize(11).TextColor(t.TextSubtle).Truncate().Grow(1).MinWidth(ui.Px(0))).
		Child(ui.Text(when).FontSize(11).TextColor(whenColor).NoWrap().Shrink(0))

	card = card.PaddingX(space3).PaddingTop(cardTopPad).PaddingBottom(space2 + 2).Child(top)
	if len(steps) > 0 {
		card = card.Child(body)
	}
	return card.Child(metaRow)
}

const (
	cardTopPad    = 6  // a board card's padding above its top line, collapsed or not
	cardTitleLine = 16 // the height of a line of a card's 13px title
)

// toggleCard opens a card over the board, or closes it when it is the one open.
func (a *App) toggleCard(id string) {
	if a.openID.Peek() == id {
		a.closeThread()
		return
	}
	a.openCard(id)
}

// doneAt is when a finished thread finished, as near as the view knows.
func doneAt(th core.ThreadView) time.Time {
	if !th.DoneAt.IsZero() {
		return th.DoneAt
	}
	return th.UpdatedAt
}

// clearedFromBoard reports whether a finished thread's card was cleared from the Done column, with the
// rest of the column or on its own, since it last finished.
func clearedFromBoard(s core.Settings, th core.ThreadView) bool {
	at := doneAt(th)
	if !at.After(s.BoardClearedAt) {
		return true
	}
	v, ok := s.BoardClearedCards[th.ID]
	if !ok {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	return err == nil && !at.After(t)
}

// clearDone clears the Done column: the cards there now leave the board, and later ones show as they
// finish.
func (a *App) clearDone() {
	at := a.now()
	a.cfg.Update(func(s core.Settings) core.Settings { s.BoardClearedAt, s.BoardClearedCards = at, nil; return s })
	a.run("Clearing Done", func(context.Context) error {
		return a.b.UpdateSettings(func(s *core.Settings) { s.BoardClearedAt, s.BoardClearedCards = at, nil })
	})
}

// clearCard clears one card from the Done column. Cards cleared before that have since left the column
// anyway are forgotten, so the list stays as short as the column.
func (a *App) clearCard(th core.ThreadView) {
	s, now := a.cfg.Peek(), a.now()
	cards := map[string]string{th.ID: doneAt(th).Format(time.RFC3339Nano)}
	for _, o := range a.threads.Peek() {
		if v, ok := s.BoardClearedCards[o.ID]; ok && o.ID != th.ID && now.Sub(doneAt(o)) <= boardDoneFor && doneAt(o).After(s.BoardClearedAt) {
			cards[o.ID] = v
		}
	}
	a.cfg.Update(func(s core.Settings) core.Settings { s.BoardClearedCards = cards; return s })
	a.run("Clearing "+th.Title, func(context.Context) error {
		return a.b.UpdateSettings(func(s *core.Settings) { s.BoardClearedCards = cards })
	})
}

// foldSize is the height (and width) of a card's chevron, and so of the card's top line: smaller than a
// small button with a pointer, so it doesn't make the line taller; a small button's size for fingers.
func (a *App) foldSize(ctx *ui.Context) float32 {
	if !a.Touch && !isCompact(ctx) {
		return 22
	}
	return 28
}

// cardFold is the chevron at the end of a card's top line that collapses the card to that line, or
// expands it again, foldSize square. A click on it doesn't open the card.
func (a *App) cardFold(ctx *ui.Context, th core.ThreadView, collapsed bool) ui.Element {
	icon, tip := icons.ChevronDown, "Collapse"
	if collapsed {
		icon, tip = icons.ChevronRight, "Expand"
	}
	s := ui.Px(a.foldSize(ctx))
	return ui.IconButton(icon).Ghost().Small().Label(tip + " " + th.Title).Tooltip(tip).Key("card-fold-" + th.ID).
		Width(s).Height(s).MinWidth(s).MinHeight(s).
		Style(ui.Style{Padding: ui.XY((a.foldSize(ctx)-14)/2, 0)}). // centers its 14px icon at this size
		OnClick(func() { a.foldCard(th.ID) })
}

// foldCard collapses a board card to one line, or expands it again. The collapsed cards are kept by
// thread ID across restarts, and as they move between columns; threads that have left the board are
// forgotten, so the list stays as short as the board.
func (a *App) foldCard(id string) {
	was := a.cfg.Peek().BoardCollapsed
	fold := !slices.Contains(was, id)
	var ids []string
	for _, o := range a.threads.Peek() {
		if !o.IsWorker || o.Status == core.StatusDiscarded {
			continue
		}
		if o.ID == id && fold || o.ID != id && slices.Contains(was, o.ID) {
			ids = append(ids, o.ID)
		}
	}
	a.cfg.Update(func(s core.Settings) core.Settings { s.BoardCollapsed = ids; return s })
	what := "Expanding the card"
	if fold {
		what = "Collapsing the card"
	}
	a.run(what, func(context.Context) error {
		return a.b.UpdateSettings(func(s *core.Settings) { s.BoardCollapsed = ids })
	})
}

// doneCard is a finished thread, in one line. Under the pointer (or always, on a phone), its time
// gives way to a button that clears it from the board; so do Delete and its menu.
func (a *App) doneCard(ctx *ui.Context, th core.ThreadView) ui.Element {
	t := ctx.Theme()
	end := ui.Element(ui.Text(shortAgo(doneAt(th), a.now())).FontSize(11).TextColor(t.TextSubtle).NoWrap().Shrink(0))
	if a.doneHover.Get() == th.ID || isCompact(ctx) {
		end = ui.IconButton(icons.X).Ghost().Small().Label("Clear " + th.Title).Tooltip("Clear from the board").
			Key("card-clear-" + th.ID).OnClick(func() { a.clearCard(th) })
	}
	row := ui.Div().Row().Align(ui.Center).Gap(space2).PaddingX(space2).Height(ui.Px(26)).Radius(radiusM).
		Cursor(ui.CursorPointer).Hover(ui.Style{Background: t.SurfaceHover}).
		Role(access.RoleButton).Label(th.Title).TabIndex(0).Key("card-" + th.ID).
		Tooltip(statusLabel(th)).
		OnMouseEnter(func() { a.doneHover.Set(th.ID) }).
		OnMouseLeave(func() {
			if a.doneHover.Peek() == th.ID {
				a.doneHover.Set("")
			}
		}).
		ContextMenu(func() []ui.MenuItem {
			items := a.folderMenu(th)
			if len(items) > 0 {
				items = append(items, ui.MenuSeparator())
			}
			return append(items, ui.MenuItem{Label: "Clear from the board", Icon: icons.X, OnClick: func() { a.clearCard(th) }})
		}).
		OnClick(func() { a.toggleCard(th.ID) }).
		OnKeyDown(func(e *ui.KeyEvent) {
			switch e.Key {
			case input.KeyEnter, input.KeySpace:
				e.StopPropagation()
				a.toggleCard(th.ID)
			case input.KeyDelete, input.KeyBackspace:
				e.StopPropagation()
				a.clearCard(th)
			}
		}).
		Child(statusMark(ctx, shownStatus(th))).
		Child(ui.Text(th.Title).FontSize(12).TextColor(t.TextMuted).Truncate().Grow(1).MinWidth(ui.Px(0))).
		Child(end)
	if a.openID.Get() == th.ID {
		row = row.Background(t.SurfaceActive)
	}
	return row
}

// addingCard is a task the user added to the board that Solo is still placing: picking its folders
// takes a moment, and it shows at the top of To do meanwhile.
type addingCard struct {
	n    int
	text string
	atts []attachment
	todo string // the todo it starts, if any
}

// startTask adds a task to the board, as addTask does; a todo's (by its ID) is linked to its card, so
// the todo is done when the card's work lands.
func (a *App) startTask(text string, list []attachment, todo string) {
	a.addingSeq++
	c := addingCard{n: a.addingSeq, text: text, atts: list, todo: todo}
	a.adding.Update(func(cs []addingCard) []addingCard { return append(slices.Clone(cs), c) })
	spec := core.WorkerSpec{Prompt: text, FromUser: true}
	for _, ref := range attachmentRefs(list) {
		if core.IsFileAttachment(ref) {
			spec.Files = append(spec.Files, ref)
		} else {
			spec.Images = append(spec.Images, ref)
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		v, err := a.b.CreateWorker(ctx, spec)
		if err == nil && todo != "" {
			a.linkTodo(todo, v.ID)
		}
		a.onUI(func() {
			a.adding.Update(func(cs []addingCard) []addingCard {
				return slices.DeleteFunc(slices.Clone(cs), func(x addingCard) bool { return x.n == c.n })
			})
			if err == nil {
				return
			}
			a.notify(ui.ToastError, "Adding the task failed", err.Error())
		})
	}()
}

// addingCardView is a task Solo is still placing, at the top of Working.
func (a *App) addingCardView(ctx *ui.Context, c addingCard) ui.Element {
	t := ctx.Theme()
	return ui.Div().Column().Gap(space1+2).Padding(space3).Radius(radiusL).
		Border(1, t.Border).Background(t.Background).Key(fmt.Sprintf("card-adding-%d", c.n)).
		Label(firstLine(c.text)).
		Child(ui.Div().Row().Align(ui.Start).Gap(space2).
			Child(ui.Div().PaddingTop(3).Child(statusMark(ctx, core.StatusStarting))).
			Child(ui.Text(firstLine(c.text)).FontSize(13).Medium().MaxLines(2).Grow(1).MinWidth(ui.Px(0)))).
		Child(ui.Div().PaddingLeft(space4 + 2).
			Child(ui.Text("Working out which folders it's about").FontSize(12).Medium().TextColor(workingColor(t)).MaxLines(2)))
}

// linkTodo links a todo to the thread that does it, besides those it has. Off the UI thread.
func (a *App) linkTodo(todo, thread string) {
	var threads []string
	for _, td := range a.b.Todos(false) {
		if td.ID == todo {
			threads = td.Threads
		}
	}
	threads = append(slices.Clone(threads), thread)
	if _, err := a.b.UpdateTodo(todo, core.TodoChange{Threads: &threads}); err != nil {
		a.notify(ui.ToastError, "Couldn't link the todo to its card", err.Error())
	}
}

// todoTray is the todos at the foot of To do: the ones Solo keeps from the user's chats. Each starts
// as a card with a click; one already on the board says where its card stands. It folds to its title,
// and isn't there when there are none.
func (a *App) todoTray(ctx *ui.Context) ui.Element {
	t := ctx.Theme()
	todos := a.todos.Get()
	if len(todos) == 0 {
		return nil
	}
	folded := a.todosFolded(ctx)
	chevron := icons.ChevronDown
	if folded {
		chevron = icons.ChevronUp
	}
	head := ui.Div().Row().Align(ui.Center).Gap(6).PaddingX(space2).Height(ui.Px(26)).Radius(radiusS).
		Cursor(ui.CursorPointer).Hover(ui.Style{Background: t.SurfaceHover}).
		Role(access.RoleButton).Label("Todos").TabIndex(0).Key("todo-fold").
		OnClick(func() {
			fold := !folded
			a.todoFold.Set(&fold)
		}).
		Child(ui.Text("Todos").FontSize(12).Semibold().TextColor(t.TextMuted).NoWrap()).
		Child(ui.Text(fmt.Sprint(len(todos))).FontSize(12).TextColor(t.TextSubtle)).
		Child(ui.Div().Grow(1)).
		Child(ui.Icon(chevron).Size(14).Color(t.TextSubtle))
	tray := ui.Div().Column().Gap(0).PaddingX(space1).PaddingTop(space1).Shrink(0).Key("board-todos").Child(head)
	if folded {
		return tray
	}
	list := ui.Div().Column()
	for _, td := range todos {
		list = list.Child(ui.Component(func(ctx *ui.Context) ui.Element { return a.trayTodo(ctx, td) }).Key("todo-" + td.ID))
	}
	// The rows keep their text and buttons space2 in from their edge; the rest of the scrollbar's
	// gutter keeps those clear of it.
	return tray.PaddingBottom(space1).
		Child(ui.Div().Column().MaxHeight(ui.Px(260)).ScrollY().PaddingRight(boardScrollGutter - space2).Child(list))
}

// trayTodo is a todo in the list above Solo's chat: under the pointer (or always, with fingers), a tick
// that marks it done and Start, which adds it to the board; once it has a card, its card's status mark,
// and a click opens the card.
func (a *App) trayTodo(ctx *ui.Context, td core.Todo) ui.Element {
	t := ctx.Theme()
	hover := ui.Local(ctx, "hover", false)
	var th *core.ThreadView
	for _, id := range td.Threads {
		if v, ok := a.thread(id); ok && v.Status != core.StatusDiscarded {
			th = &v
			if !core.Finished(v.Status) {
				break // the one still working says most
			}
		}
	}
	starting := slices.ContainsFunc(a.adding.Get(), func(c addingCard) bool { return c.todo == td.ID })
	// The mark is its card's, as the board shows it; a todo with no card has an empty circle.
	var mark ui.Element = ui.Icon(icons.Circle).Size(14).Color(t.TextSubtle)
	switch {
	case th != nil:
		mark = statusMark(ctx, shownStatus(*th)).Tooltip(statusLabel(*th))
	case starting:
		mark = statusMark(ctx, core.StatusStarting).Tooltip("Starting")
	}
	row := ui.Div().Row().Align(ui.Center).Gap(space2).PaddingX(space2).PaddingY(2).MinHeight(ui.Px(24)).Radius(radiusM).
		OnMouseEnter(func() { hover.Set(true) }).OnMouseLeave(func() { hover.Set(false) }).
		Child(ui.Div().Width(ui.Px(16)).Shrink(0).Center().Child(mark))
	text := ui.Text(td.Text).FontSize(13).MaxLines(2).Grow(1).MinWidth(ui.Px(0))
	switch {
	case th != nil:
		id := th.ID
		return row.Cursor(ui.CursorPointer).Hover(ui.Style{Background: t.SurfaceHover}).
			Role(access.RoleButton).Label(td.Text).TabIndex(0).Tooltip(th.Title).
			OnClick(func() { a.toggleCard(id) }).
			Child(text)
	case starting:
		return row.Child(text.TextColor(t.TextMuted))
	}
	row = row.Hover(ui.Style{Background: t.SurfaceHover}).Child(text)
	if hover.Get() || a.Touch || isCompact(ctx) {
		row = row.
			Child(ui.IconButton(icons.Check).Ghost().Small().Key("todo-done-" + td.ID).Label("Mark “" + td.Text + "” done").
				Tooltip("Done").OnClick(func() { a.completeTodo(td) })).
			Child(ui.Button("Start").Small().Primary().Key("todo-start-" + td.ID).
				Tooltip("Add it to the board: Solo works out where it goes").
				OnClick(func() { a.startTask(td.Text, nil, td.ID) }))
	}
	return row
}

// boardUsage is the usage limits at the foot of To do, side by side: each one's name, the share used
// and a thin bar, colored as in the rail, which opens the Usage page. When nothing says how much is
// used, the notice that a limit is near or reached; else nothing.
func (a *App) boardUsage(ctx *ui.Context) ui.Element {
	t := ctx.Theme()
	limits, now := a.rate.Get(), a.now()
	row := ui.Div().Row().Wrap().Gap(space3).Width(ui.Full).MinWidth(ui.Px(0))
	n := 0
	for _, e := range limits {
		used, ok := core.UsedFraction(e)
		if !ok {
			continue
		}
		n++
		short, _ := limitName(e.RateLimitType)
		if short != "7d" {
			short = strings.TrimPrefix(short, "7d ") // "Opus": the weekly one, by the 7d beside it
		}
		c := usageColor(t, e, used)
		pctColor := t.TextMuted
		if c != t.Accent {
			pctColor = c
		}
		row = row.Child(ui.Div().Column().Gap(4).Grow(1).Basis(ui.Px(0)).MinWidth(ui.Px(56)).
			Key("usage-" + e.RateLimitType).Tooltip(usageTip(e, used, true, now)).
			Child(ui.Div().Row().Align(ui.Center).Gap(space1).
				Child(ui.Text(short).FontSize(11).TextColor(t.TextSubtle).NoWrap().Truncate().Grow(1).MinWidth(ui.Px(0))).
				Child(ui.Text(fmt.Sprintf("%d%%", percent(used))).FontSize(11).Medium().TextColor(pctColor).NoWrap())).
			Child(usageBar(t, e, used, now, 3, 1.5, "board-usage-pace-"+e.RateLimitType).Width(ui.Full)))
	}
	foot := ui.Div().Column().Shrink(0).PaddingX(space1).PaddingBottom(space1).Key("board-usage")
	box := ui.Div().Column().PaddingX(space2).PaddingY(space2).Radius(radiusM)
	switch {
	case n > 0:
		box = box.Child(row)
	default:
		notice := usageNotice(ctx, limits, now)
		if notice == nil {
			return nil
		}
		box = box.Child(ui.Div().Row().Child(notice))
	}
	return foot.Child(ui.Div().Column().PaddingTop(space1).BorderEdges(ui.Edges{Top: 1}, t.Border).
		Child(a.opensUsage(ctx, box)))
}
