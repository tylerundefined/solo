package gui

import (
	"github.com/tyler-builds/jamb/ui"

	"github.com/tyler-builds/solo/internal/core"
)

// todosFolded reports whether the To do list above Solo's chat is folded: as the user last left it, or
// else folded in a compact window, where the height is better spent on the chat, and open in a wider one.
func (a *App) todosFolded(ctx *ui.Context) bool {
	if f := a.todoFold.Get(); f != nil {
		return *f
	}
	return isCompact(ctx)
}

// completeTodo ticks a todo off, with an Undo.
func (a *App) completeTodo(td core.Todo) {
	a.todos.Update(func(ts []core.Todo) []core.Todo { // drop it now; the backend agrees shortly
		out := make([]core.Todo, 0, len(ts))
		for _, x := range ts {
			if x.ID != td.ID {
				out = append(out, x)
			}
		}
		return out
	})
	id, text := td.ID, td.Text
	go func() {
		if err := a.b.CompleteTodo(id); err != nil {
			a.onUI(func() { a.notify(ui.ToastError, "Couldn't complete it", err.Error()) })
			a.onChange(core.Change{Kind: core.ChangeTodos})
			return
		}
		a.onUI(func() {
			if a.undoToast != nil {
				a.undoToast("“"+text+"” done.", func() {
					open := false
					go a.b.UpdateTodo(id, core.TodoChange{Done: &open})
				})
			}
		})
	}()
}
