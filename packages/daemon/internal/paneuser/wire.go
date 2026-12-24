package paneuser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

type Request struct {
	Op       string          `json:"op"`
	Path     string          `json:"path"`
	Deadline time.Time       `json:"deadline"`
	Body     json.RawMessage `json:"body,omitempty"`
}

type EndRequest struct {
	Session int `json:"session"`
}

type SelfTestAnswer struct {
	UID    int      `json:"uid"`
	GID    int      `json:"gid"`
	Groups []int    `json:"groups"`
	PID    int      `json:"pid"`
	Names  []string `json:"names"`
}

type CanReadRequest struct {
	Paths []string `json:"paths"`
}

type CanReadAnswer struct {
	Path     string `json:"path"`
	Readable bool   `json:"readable"`
	Why      string `json:"why,omitempty"`
}

type RunRequest struct {
	Argv []string          `json:"argv"`
	Dir  string            `json:"dir"`
	Env  map[string]string `json:"env,omitempty"`
}

type RunAnswer struct {
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
	Exit   int    `json:"exit"`
	Error  string `json:"error,omitempty"`
}

const (
	ActProvision     = "provision"
	ActRemove        = "remove"
	ActRemoveIssue   = "remove-issue"
	ActState         = "state"
	ActPrepareReview = "prepare-review"
)

type WorkspaceRequest struct {
	Act              string            `json:"act"`
	Tools            map[string]string `json:"tools"`
	StateDir         string            `json:"state_dir,omitempty"`
	Repo             string            `json:"repo,omitempty"`
	Issue            string            `json:"issue,omitempty"`
	DefaultBranch    string            `json:"default_branch,omitempty"`
	CredentialHelper string            `json:"credential_helper,omitempty"`
	CredentialDir    string            `json:"credential_dir,omitempty"`
	Workspace        WorkspaceAt       `json:"workspace,omitempty"`
	Base             string            `json:"base,omitempty"`
	Head             string            `json:"head,omitempty"`
	OriginURL        string            `json:"origin_url,omitempty"`
	GitBase          string            `json:"git_base,omitempty"`
	GitCA            string            `json:"git_ca,omitempty"`
	Checkout         *SessionCheckout  `json:"checkout,omitempty"`
}

type SessionCheckout struct {
	Ref       string `json:"ref"`
	Commit    string `json:"commit,omitempty"`
	Base      string `json:"base,omitempty"`
	CopyKey   string `json:"copy_key,omitempty"`
	RequestID string `json:"request_id"`
}

type CheckoutResult struct {
	Head string `json:"head"`
	Base string `json:"base,omitempty"`
}

type WorkspaceAt struct {
	Dir           string `json:"dir,omitempty"`
	Bookmark      string `json:"bookmark,omitempty"`
	Clone         string `json:"clone,omitempty"`
	Repo          string `json:"repo,omitempty"`
	DefaultBranch string `json:"default_branch,omitempty"`
}

type ConfigureCredentialRequest struct {
	StateDir string            `json:"state_dir"`
	Tools    map[string]string `json:"tools"`
}

type GateRequest struct {
	Env            map[string]string `json:"env"`
	WorkDir        string            `json:"work_dir"`
	Invocation     string            `json:"invocation"`
	Prefix         []string          `json:"prefix,omitempty"`
	Timeout        time.Duration     `json:"timeout"`
	Attempts       int               `json:"attempts,omitempty"`
	Contract       int               `json:"contract"`
	RoleReferences string            `json:"role_references,omitempty"`
}

type WarmCodegraphRequest struct {
	Dir      string `json:"dir"`
	LogDir   string `json:"log_dir"`
	Repairer string `json:"repairer,omitempty"`
}

type SearchedDir struct {
	Dir  string `json:"dir"`
	What string `json:"what,omitempty"`
}

type FindSessionRequest struct {
	Recorded string        `json:"recorded,omitempty"`
	ID       string        `json:"id,omitempty"`
	Dirs     []SearchedDir `json:"dirs,omitempty"`
	DirsOnly bool          `json:"dirsOnly,omitempty"`
}

type FindSessionAnswer struct {
	Found    string        `json:"found,omitempty"`
	Searched []SearchedDir `json:"searched,omitempty"`
	Skipped  []string      `json:"skipped,omitempty"`
	Error    string        `json:"error,omitempty"`
}

type CarrySessionRequest struct {
	Dir      string    `json:"dir"`
	Name     string    `json:"name"`
	Modified time.Time `json:"modified"`
}

const (
	LineLock    = "lock"
	LineUnlock  = "unlock"
	LineSlot    = "slot"
	LineRelease = "release"
	LineToken   = "token"
	LineBytes   = "bytes"
	LineLog     = "log"
	LineStep    = "step"
	LineClone   = "clone"
	LinePassed  = "passed"
	LineDone    = "done"
)

type ActLine struct {
	Kind             string          `json:"kind"`
	Text             string          `json:"text,omitempty"`
	Workspace        WorkspaceAt     `json:"workspace,omitempty"`
	Reason           string          `json:"reason,omitempty"`
	Path             string          `json:"path,omitempty"`
	Error            string          `json:"error,omitempty"`
	Checkout         *CheckoutResult `json:"checkout,omitempty"`
	CheckoutMismatch bool            `json:"checkout_mismatch,omitempty"`
}

type ActReply struct {
	Kind  string `json:"kind"`
	Token string `json:"token,omitempty"`
	Bytes []byte `json:"bytes,omitempty"`
	Last  bool   `json:"last,omitempty"`
	Error string `json:"error,omitempty"`
}

type Replies struct {
	mu sync.Mutex
	to io.Writer
}

func (r *Replies) Send(v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("the reply to the pane user's helper: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.to == nil {
		return errors.New("no helper is running: a reply is sent from inside the answer function of the Host call this Replies was given to")
	}
	if _, err := r.to.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("write a reply to the pane user's helper: %w", err)
	}
	return nil
}

func (r *Replies) bind(to io.Writer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.to = to
}

func (r *Replies) unbind() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.to = nil
}

type repliesContextKey struct{}

func WithReplies(ctx context.Context, replies *Replies) context.Context {
	return context.WithValue(ctx, repliesContextKey{}, replies)
}

func repliesFrom(ctx context.Context) *Replies {
	replies, _ := ctx.Value(repliesContextKey{}).(*Replies)
	return replies
}
