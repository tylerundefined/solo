package gui

import (
	"fmt"
	"strings"
	"time"

	"github.com/tyler-builds/jamb/access"
	"github.com/tyler-builds/jamb/ui"

	"github.com/tyler-builds/solo/internal/agent"
)

// usageHigh is the share of a limit from which its bar turns to the warning color, even before Claude
// warns.
const usageHigh = 0.8

// claudeWarnFrom is the share of a limit below which Claude Code ignores the server's allowed_warning
// status. The server sets it once usage passes any of its warning thresholds, early ones (25%, say)
// included, so it alone doesn't mean the limit is close; Claude Code only warns from this share on.
const claudeWarnFrom = 0.7

// limitNames are the short label and the full name of each kind of usage limit.
var limitNames = map[string][2]string{
	"five_hour":                  {"5h", "5-hour limit"},
	"seven_day":                  {"7d", "Weekly limit"},
	"seven_day_opus":             {"7d Opus", "Weekly Opus limit"},
	"seven_day_sonnet":           {"7d Sonnet", "Weekly Sonnet limit"},
	"seven_day_overage_included": {"7d extra", "Weekly included extra usage"},
	"overage":                    {"Extra", "Extra usage"},
	"":                           {"Usage", "Usage limit"},
}

// limitName is a limit's short label and full name.
func limitName(kind string) (short, full string) {
	if n, ok := limitNames[kind]; ok {
		return n[0], n[1]
	}
	return strings.ReplaceAll(kind, "_", " "), strings.ReplaceAll(kind, "_", " ") + " limit"
}

// nearLimit reports whether a limit not yet reached is close to it, by how much of it is used: most of
// it, or enough that Claude Code would warn, when the server warns. When how much is used isn't known,
// the server's warning is all there is to go by.
func nearLimit(e agent.Event, used float64, known bool) bool {
	switch {
	case e.Status == "rejected":
		return false
	case !known:
		return e.Status == "allowed_warning"
	}
	return used >= usageHigh || (e.Status == "allowed_warning" && used >= claudeWarnFrom)
}

// usageColor is the color of a limit's bar: the accent, the warning color once it is near the limit, and
// the danger color once it is reached.
func usageColor(t *ui.Theme, e agent.Event, used float64) ui.Color {
	switch {
	case e.Status == "rejected":
		return t.Danger
	case nearLimit(e, used, true):
		return t.Warning
	}
	return t.Accent
}

// resetLine says when a limit resets: "Resets at 3:40 PM (in 2h 14m)", or for one further off,
// "Resets Tue Nov 17, 3:40 PM".
func resetLine(resetsAt float64, now time.Time) string {
	if resetsAt <= 0 {
		return ""
	}
	at := time.Unix(int64(resetsAt), 0).Local()
	d := at.Sub(now)
	switch {
	case d <= 0:
		return "Resets now"
	case d < 24*time.Hour:
		in := fmt.Sprintf("%dm", int(d.Minutes()))
		if d >= time.Hour {
			in = fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
		}
		return fmt.Sprintf("Resets at %s (in %s)", at.Format("3:04 PM"), in)
	}
	return "Resets " + at.Format("Mon Jan 2, 3:04 PM")
}

// usageTip is a limit's tooltip: its full name, how much is used, its state, how that compares with an
// even pace to the reset, and when it resets.
func usageTip(e agent.Event, used float64, known bool, now time.Time) string {
	_, full := limitName(e.RateLimitType)
	parts := []string{full}
	if known {
		parts[0] += fmt.Sprintf(": %d%% used", percent(used))
	}
	switch {
	case e.Status == "rejected":
		parts = append(parts, "Limit reached")
	case nearLimit(e, used, known):
		parts = append(parts, "Near the limit")
	}
	if p, ok := pace(e, now); ok && known {
		parts = append(parts, fmt.Sprintf("Pace: %d%% by now · %s", percent(p), paceGap(used, p)))
	}
	if r := resetLine(e.ResetsAt, now); r != "" {
		parts = append(parts, r)
	}
	return strings.Join(parts, "\n")
}

func percent(used float64) int { return int(used*100 + 0.5) }

// limitWindows is how long each kind of usage limit's window runs, from its start to its reset. A kind
// not here has no fixed window, so no pace.
var limitWindows = map[string]time.Duration{
	"five_hour":                  5 * time.Hour,
	"seven_day":                  7 * 24 * time.Hour,
	"seven_day_opus":             7 * 24 * time.Hour,
	"seven_day_sonnet":           7 * 24 * time.Hour,
	"seven_day_overage_included": 7 * 24 * time.Hour,
}

// pace is the share of a limit's window that has passed by now: how much of the limit an even pace to
// the reset would have used. False when it isn't known: a kind with no fixed window, no reset time, a
// reset already past, or one further off than a whole window.
func pace(e agent.Event, now time.Time) (float64, bool) {
	window, ok := limitWindows[e.RateLimitType]
	if !ok || e.ResetsAt <= 0 {
		return 0, false
	}
	left := time.Unix(0, int64(e.ResetsAt*1e9)).Sub(now)
	if left <= 0 || left > window {
		return 0, false
	}
	return min(max(1-float64(left)/float64(window), 0), 1), true
}

// paceGap compares how much of a limit is used with its pace: "on pace" within 2 points of it, else how
// far under or ahead of it, "8% under" or "12% ahead".
func paceGap(used, p float64) string {
	d := percent(used) - percent(p)
	switch {
	case d > 2:
		return fmt.Sprintf("%d%% ahead", d)
	case d < -2:
		return fmt.Sprintf("%d%% under", -d)
	}
	return "on pace"
}

// paceTick is the width of the mark on a usage bar at its pace.
const paceTick = 2

// usageBar is a limit's bar, colored as usageColor says, height px high with ends rounded by radius. When
// its pace is known, a tick marks the pace on it: a fill that runs past the tick is ahead of an even pace
// to the reset, one that stops short of it has room to spare. The tick, keyed tickKey, is muted text in a
// halo of the page's color, so it shows over the empty track and over a fill of any color, the accent
// (which is near the text color) included; it stands a pixel proud of the bar at each end. It lies over
// the bar only to be seen: it is hidden from assistive technology and has no handlers, so a click or
// hover on it is the row's.
func usageBar(t *ui.Theme, e agent.Event, used float64, now time.Time, height, radius float32, tickKey string) *ui.DivElement {
	_, full := limitName(e.RateLimitType)
	bar := ui.ProgressBar(used).Label(full).Color(usageColor(t, e, used)).HideValue().Width(ui.Full).MinWidth(ui.Px(0)).
		Styles(ui.ProgressBarStyle{Track: ui.Style{Height: ui.Px(height), Radius: radius}, Fill: ui.Style{Radius: radius}})
	wrap := ui.Div().Column().MinWidth(ui.Px(0)).Child(bar)
	p, ok := pace(e, now)
	if !ok {
		return wrap
	}
	const halo = 1
	w := float32(paceTick + 2*halo)
	// The tick's left edge runs from the bar's left end to its width short of the right end, so the
	// tick stays on the bar at either extreme.
	return wrap.Child(ui.Div().Absolute().Top(0).Bottom(0).Left(0).Right(w).Row().Align(ui.Center).AccessHidden().
		Child(ui.Div().Width(ui.Percent(float32(p * 100))).Shrink(0)).
		Child(ui.Div().Width(ui.Px(w)).Height(ui.Px(height + 2)).Shrink(0).PaddingX(halo).Radius(1).
			Background(t.Background).Key(tickKey).
			Child(ui.Div().Width(ui.Px(paceTick)).Height(ui.Full).Background(t.TextMuted))))
}

// usageNotice says a limit is near or reached, for when nothing says how much of it is used; nil when
// none is.
func usageNotice(ctx *ui.Context, limits []agent.Event, now time.Time) ui.Element {
	t := ctx.Theme()
	var worst *agent.Event
	for i, e := range limits {
		if e.Status == "rejected" || (nearLimit(e, 0, false) && (worst == nil || worst.Status != "rejected")) {
			worst = &limits[i]
		}
	}
	if worst == nil {
		return nil
	}
	status, c := "Near the usage limit", t.Warning
	if worst.Status == "rejected" {
		status, c = "Usage limit reached", t.Danger
	}
	return ui.Div().Row().Align(ui.Center).Gap(6).PaddingX(space2).Height(ui.Px(24)).Radius(12).
		Background(c.Alpha(0.12)).Key("usage-notice").Tooltip(usageTip(*worst, 0, false, now)).
		Child(dot(c, 6)).
		Child(ui.Text(status).FontSize(12).Medium().TextColor(c).Truncate().MinWidth(ui.Px(0)))
}

// opensUsage makes the usage limits a button that opens the Usage page.
func (a *App) opensUsage(ctx *ui.Context, el *ui.DivElement) *ui.DivElement {
	return el.Cursor(ui.CursorPointer).Hover(ui.Style{Background: ctx.Theme().SurfaceHover}).
		Role(access.RoleButton).Label("Usage").TabIndex(0).OnClick(a.openUsage)
}
