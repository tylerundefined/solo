// Package api is the interface between Solo's UI and the engine it drives. The desktop app implements
// it over the engine in the same process; a web page implements it over an encrypted connection to a
// machine that runs Solo (internal/remote).
package api

import (
	"context"
	"image"
	"time"

	"github.com/tyler-builds/solo/internal/agent"
	"github.com/tyler-builds/solo/internal/core"
	"github.com/tyler-builds/solo/internal/forge"
	"github.com/tyler-builds/solo/internal/git"
)

// MaxImageUpload is the largest image file SaveImageData takes. A larger image than Claude takes is
// scaled down, so this bounds what is read, not what is sent on.
const MaxImageUpload = 16 << 20

// MaxFileUpload is the largest file SaveFile and ImportFile take.
const MaxFileUpload = core.MaxFileSize

// Backend is what the UI drives: the engine and the orchestrator.
//
// The methods that only read state (Threads, Thread, Items, PendingQuestions, Todos, Settings,
// RepoPaths, PlainFolders, RateLimits) are called on the UI thread and must not wait on anything slow. A
// backend that fetches its state returns what it has and reports a change when more arrives.
type Backend interface {
	Threads() []core.ThreadView
	Thread(id string) (core.ThreadView, bool)
	Items(ctx context.Context, threadID string, limit int) ([]core.Item, error)
	PendingQuestions(threadID string) []core.PendingQuestion
	Subscribe(f func(core.Change)) func()
	Todos(done bool) []core.Todo
	CompleteTodo(id string) error
	UpdateTodo(id string, ch core.TodoChange) (core.Todo, error)

	// A message's attachments are named by the references SaveImage, SaveImageData and ImportImage
	// return (images, which Claude sees), and SaveFile and ImportFile (files, which it is told the paths
	// of): core.IsFileAttachment tells them apart.
	SendToOrchestrator(ctx context.Context, text string, attachments ...string) error
	// CreateWorker starts a worker thread: a card the user adds to the board (spec.FromUser). Its
	// Images and Files are attachment references, as for Send. Without a repository, Solo picks the
	// folders the prompt is about.
	CreateWorker(ctx context.Context, spec core.WorkerSpec) (core.ThreadView, error)
	Send(ctx context.Context, threadID, text string, attachments ...string) error
	// SaveImage stores a decoded image, such as one pasted from the clipboard, as an attachment.
	SaveImage(img image.Image) (string, error)
	// SaveImageData stores an image file's contents (PNG, JPEG, GIF or WebP, at most MaxImageUpload) as
	// an attachment.
	SaveImageData(ctx context.Context, data []byte) (string, error)
	// ImportImage stores a copy of an image file on the machine that runs Solo as an attachment. A web
	// page has no such files and uses SaveImageData.
	ImportImage(path string) (string, error)
	// SaveFile stores a file's contents (any file, at most MaxFileUpload) as an attachment named name,
	// copied onto the machine that runs Solo. progress, when not nil, is told how many bytes have
	// arrived there, off the UI thread. Cancelling ctx stops it, and what arrived is removed.
	SaveFile(ctx context.Context, name string, data []byte, progress func(int64)) (string, error)
	// ImportFile stores a copy of a file on the machine that runs Solo as an attachment. A web page has
	// no such files and uses SaveFile.
	ImportFile(path string) (string, error)
	// ReadImage returns an attachment's contents. With maxSide above zero, an image with a longer side
	// comes scaled down to it.
	ReadImage(ctx context.Context, ref string, maxSide int) ([]byte, error)
	Interrupt(ctx context.Context, threadID string) error
	// ReviewCard has a fresh session review a card's work on model (empty: the reviewer model in
	// Settings), and sends its findings to the card's builder (see core.Core.ReviewCard).
	ReviewCard(ctx context.Context, threadID, model string) error
	// StopCard stops whatever works on a card: a review, and its builder (see core.Core.StopCard).
	StopCard(ctx context.Context, threadID string) error
	Answer(threadID, toolUseID string, answers map[string]string) error
	Dismiss(threadID, toolUseID string) error

	Changes(ctx context.Context, threadID string) ([]git.FileChange, error)
	Diff(ctx context.Context, threadID string) (string, error)
	Merge(ctx context.Context, threadID string) (string, error)
	MergeLocal(ctx context.Context, threadID string) (string, error)
	OpenPR(ctx context.Context, threadID string, draft bool) (forge.PR, error)
	MarkReady(ctx context.Context, threadID string) error
	OpenPRFor(ctx context.Context, threadID, repo string, draft bool) ([]forge.PR, error)
	MergeRepo(ctx context.Context, threadID, repo string) (string, error)
	SetThreadModel(ctx context.Context, threadID, model, effort string) error
	// SetScratch turns a worker's scratch mode on or off: a thread the user doesn't mean to land
	// (see core.Core.SetScratch).
	SetScratch(ctx context.Context, threadID string, on bool) error
	SearchMessages(ctx context.Context, query string, limit int) ([]core.SearchHit, error)
	// Skills lists the skills and commands a conversation can invoke with "/"; with threadID "", the
	// skills Settings offers for pull request text (see core.Core.Skills).
	Skills(ctx context.Context, threadID string) ([]core.Skill, error)
	// SearchPaths finds files and folders in a thread's working folder, for an "@" mention.
	SearchPaths(ctx context.Context, threadID, query string, limit int) ([]core.PathHit, error)
	Discard(ctx context.Context, threadID string) error
	Done(ctx context.Context, threadID string) error
	Restore(ctx context.Context, threadID string) error

	Settings() core.Settings
	UpdateSettings(f func(*core.Settings)) error
	RepoPaths() []string
	PlainFolders() []string
	InitRepo(ctx context.Context, folder string) (string, error)
	RateLimits() []agent.Event
	// Usage is the usage history the Usage page draws (see core.Core.Usage). It reads the database:
	// call it off the UI thread.
	Usage(ctx context.Context) (core.UsageReport, error)
	CheckClaude(ctx context.Context, override string) core.ClaudeStatus
}

// Uploads is a backend on the machine that runs Solo that takes a file in parts, as a device sends one
// (see core.Core.BeginFile).
type Uploads interface {
	BeginFile(name string, size int64) (FileUpload, error)
}

// FileUpload is a file arriving in parts: Write them in order, then Finish with the SHA-256 sum of the
// whole, which checks it and returns the attachment's reference, or Abort, which removes what arrived.
type FileUpload interface {
	Write(p []byte) (int, error)
	Finish(sum []byte) (string, error)
	Abort()
}

// Watcher is a backend that wants to know which threads the UI shows, such as one that fetches their
// transcripts from another machine. The UI calls Watch when the threads on screen change; it must not
// block.
type Watcher interface {
	Watch(threadIDs []string)
}

// Opener is a backend that wants to know which thread the UI has open beside Solo's conversation, ""
// for none: what the user reads there first-hand, Solo needn't recap (see Viewers). The UI calls Open
// when that changes; it must not block.
type Opener interface {
	Open(threadID string)
}

// Viewers is an engine shared by several UIs (the desktop window, paired devices) that keeps which
// thread each has open (core.Core.SetViewing). A host serving devices tells it each device's, with the
// time it lapses unless the device renews it.
type Viewers interface {
	SetViewing(viewer, threadID string, until time.Time)
}

// Clock is a backend on another machine, whose clock may differ from this one's. The engine's times
// (when a turn or background work began, when a thread changed) are the machine's, so the UI measures
// them against Now, the machine's time, rather than its own clock. Now is called on the UI thread and
// must not block. A backend that isn't a Clock shares this process's clock.
type Clock interface {
	Now() time.Time
}

// Setup is a backend on the machine that runs Solo, which the first-run setup checks and sets up: the
// folders that hold its projects and the tools that open pull requests. A backend that drives another
// machine (a web page's) isn't one, so a page never shows the setup: that machine is set up at the
// machine. Both calls can be slow (they read folders and run programs); call them off the UI thread.
type Setup interface {
	// SuggestFolders lists the folders where projects are commonly kept that hold repositories and
	// aren't searched yet (see core.Core.SuggestFolders).
	SuggestFolders(ctx context.Context) []core.FolderSuggestion
	// CheckForges says, for each forge the repositories push to, whether its CLI is installed and
	// signed in (see core.Core.CheckForges).
	CheckForges(ctx context.Context) []core.ForgeStatus
}

// Secrets is a backend on the machine that runs Solo, which keeps the secrets agents ask the user for
// (request_secret) in the OS keyring. A web page's backend isn't one: a secret is typed and managed only
// at the machine, so that its value never crosses the relay or reaches a device. A page shows that a
// request waits there, and can decline it (Dismiss). No method returns a value.
type Secrets interface {
	// Secrets lists the secrets kept, by name.
	Secrets() []core.SecretInfo
	// SecretsAvailable says why secrets can't be kept on this machine (no usable OS keyring), or nil.
	SecretsAvailable() error
	// ProvideSecret saves the value the user typed for a pending request (core.PendingQuestion.Secret)
	// and tells the agent it was saved.
	ProvideSecret(threadID, toolUseID, value string) error
	// SetSecret adds a secret or replaces its value; DeleteSecret removes it.
	SetSecret(name, value string) error
	DeleteSecret(name string) error
}
