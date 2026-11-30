package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/shellword"
)

// ErrDenied is the memory store's access denial: what a test's DenyNext answers, and what
// AccessDenied and DefiniteRefusal read.
var ErrDenied = errors.New("the memory store refused the call")

// errAnswerLost is what a call answers after LoseNext: it was applied, and its answer lost.
var errAnswerLost = errors.New("the answer to a call the memory store applied was lost")

// readPermission is what reading a memory secret's tags or value needs.
const readPermission = "read access to the memory secrets file"

// Writer is the memory store's writer: the Store it opened over the memory secrets file, which it
// writes. Each write takes the file's lock, reads it, changes it, writes a whole new file beside
// it and renames that over it, so a reader never sees half a file. FailNext, Fail and Calls reach
// its calls too: create, set, tags, delete and restore.
type Writer struct {
	*Store
	// prefix is the agent secrets' prefix the broker's settings name, from which a printed command
	// names a secret as a session asks for it.
	prefix string
	// mu guards lose and hang, the test hooks of the next calls.
	mu   sync.Mutex
	lose map[string]*atomic.Bool
	hang map[string]bool
	// applied is Options.Applied as the writer was opened with it.
	applied func(call string)
	// deadline bounds each store call it makes (secretstore.WriterOptions.CallDeadline).
	deadline secretstore.CallDeadline
}

// Kind is the memory store as a line names its kind: its name, "memory", as the CLI's lines
// printed it for a store they did not know.
func (Backend) Kind() string { return "memory" }

// Place is "file <path>", the memory secrets file the settings name, as their address lets it
// print (secretstore.Settings.Print), "" for none.
func (Backend) Place(s secretstore.Settings) string {
	if path := s.Fields[settingsFile]; path != "" {
		return "file " + s.Print(path)
	}
	return ""
}

// HelpRows is none: the memory store reads no environment variable of the CLI's.
func (Backend) HelpRows() []secretstore.HelpRow { return nil }

// ProfileHint is none: the memory store signs in nobody, so it has no clause of the --profile
// refusal.
func (Backend) ProfileHint() (secretstore.ProfileHint, bool) { return secretstore.ProfileHint{}, false }

// settingsFile is the memory store's settings field naming its file.
const settingsFile = "memory_secrets_file"

// OpenWriter opens the writer over the file the broker's settings name (memory_secrets_file). On a
// system without a file lock between processes it refuses before any write (fileLockMissing). The
// writer reads the file at its path, following a symbolic link (readFile), writes it there (edit,
// which refuses a path that is a symbolic link), and every line and error it makes names the file
// as secretstore.Settings.Print prints it. A test sees it through its own options (Options, from
// opts); it refuses options for it that are not an Options.
func (Backend) OpenWriter(_ context.Context, s secretstore.Settings, opts secretstore.WriterOptions) (secretstore.Writer, error) {
	own, err := secretstore.OptionsFor[Options](opts)
	if err != nil {
		return nil, err
	}
	if err := fileLockMissing(); err != nil {
		return nil, err
	}
	path := s.Fields[settingsFile]
	if path == "" {
		return nil, errors.New("the broker's settings name no memory_secrets_file, so there is no memory store to write")
	}
	store, err := openShown(path, s.Print(path))
	if err != nil {
		return nil, err
	}
	w := &Writer{Store: store, prefix: s.Prefix, lose: map[string]*atomic.Bool{}, hang: map[string]bool{}, applied: own.Applied, deadline: opts.CallDeadline}
	if own.Opened != nil {
		own.Opened(w)
	}
	return w, nil
}

// LoseNext makes the next call of kind call apply and then answer that its answer was lost, and
// answers fired, which reports whether that call came and lost its answer.
func (w *Writer) LoseNext(call string) (fired func() bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f := &atomic.Bool{}
	w.lose[call] = f
	return f.Load
}

// DenyNext makes the next call of kind call refused as access denied, the service's own text
// being message, which no error this writer answers prints: the store's FailNext of that refusal.
func (w *Writer) DenyNext(call, message string) {
	w.Store.FailNext(call, secretstore.Failure{Call: call, Words: "the memory store refused the call", Err: fmt.Errorf("%w: %s", ErrDenied, message)})
}

// HangNext makes the next call of kind call answer nothing until its context ends, and then the
// context's error, having done nothing: a store call no store answers, as a network store's can
// be. The file store itself never hangs; this is how a test reaches the caller's deadline.
func (w *Writer) HangNext(call string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.hang[call] = true
}

// takeHooks answers the loss armed for the next call of kind call (nil for none) and whether it
// hangs, clearing both.
func (w *Writer) takeHooks(call string) (lost *atomic.Bool, hang bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	lost = w.lose[call]
	delete(w.lose, call)
	hang = w.hang[call]
	delete(w.hang, call)
	return lost, hang
}

// start counts one call of kind call as the store counts its reads, answers the error a test set
// for it (FailNext, Fail, DenyNext), and waits for ctx to end when HangNext asked; lost is the
// loss armed for it, nil for none, which the call sets once it applied and lost its answer.
func (w *Writer) start(ctx context.Context, call string) (lost *atomic.Bool, err error) {
	w.Store.mu.Lock()
	err = w.Store.begin(call)
	w.Store.mu.Unlock()
	if err != nil {
		return nil, err
	}
	lost, hang := w.takeHooks(call)
	if hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return lost, nil
}

// didApply runs Options.Applied, where it is set, for a write of kind call that changed the file.
func (w *Writer) didApply(call string) {
	if w.applied != nil {
		w.applied(call)
	}
}

// lostAnswer is a call's answer once it was applied and its answer lost.
func lostAnswer(call string) error {
	return secretstore.Failure{Call: call, Words: "the memory store applied the call and its answer was lost", Err: errAnswerLost}
}

// edit changes the file under its lock: it reads the secrets, calls change with them, and, when
// change answers no error, writes them back whole, then has the store read the file again. It
// refuses a path that is a symbolic link, since the rename that puts the new content in place
// would replace the link with a file of its own; a read follows the link. It checks before it
// takes the lock, so a refused write creates no lock file beside the link, and again under the
// lock, before it reads, so a link made after the first check is refused too. It
// waits for the lock only until ctx ends, and checks ctx again before it writes, so a call whose
// time ran out writes nothing. written reports whether it replaced the file, which it has done
// whatever it answers after that.
func (w *Writer) edit(ctx context.Context, change func(secrets []Secret) ([]Secret, error)) (written bool, err error) {
	if err := w.refuseSymlink(); err != nil {
		return false, err
	}
	unlock, err := lockFile(ctx, w.path+".lock")
	if err != nil {
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return false, fmt.Errorf("lock %s: another writer held it until the call's time ran out, so nothing was written: %w", w.shown, err)
		}
		return false, fileFailure("lock", w.shown, err)
	}
	defer unlock()
	if err := w.refuseSymlink(); err != nil {
		return false, err
	}
	removeStaleCopies(w.path)
	data, err := readFile(w.path, w.shown)
	if err != nil {
		return false, err
	}
	secrets, err := parseFile(w.shown, data)
	if err != nil {
		return false, err
	}
	secrets, err = change(secrets)
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("write %s: the call's time ran out before the write, so nothing was written: %w", w.shown, err)
	}
	if err := writeWhole(w.path, secrets); err != nil {
		return false, fileFailure("write", w.shown, err)
	}
	if err := syncDir(w.path); err != nil {
		return true, fileFailure("sync the directory of", w.shown, err)
	}
	w.Store.mu.Lock()
	defer w.Store.mu.Unlock()
	return true, w.Store.follow()
}

// writeWhole writes secrets as path's whole new content: a file beside it (tempPrefix), mode
// 0600, synced to disk, then renamed over it, so a reader of path reads the old file or the new
// one and never part of either. Its errors name the paths the calls were handed; its caller
// prints them through fileFailure.
func writeWhole(path string, secrets []Secret) error {
	entries := make([]fileSecret, 0, len(secrets))
	for _, s := range secrets {
		entries = append(entries, fileSecret{Secret: s})
	}
	data, err := json.MarshalIndent(file{Secrets: entries}, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), tempPrefix(path)+"*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// refuseSymlink refuses the file's path where it is a symbolic link, which a write's rename would
// replace with a file of its own.
func (w *Writer) refuseSymlink() error {
	if info, err := os.Lstat(w.path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("write %s: it is a symbolic link, which a write would replace with a file of its own, so nothing was written: name the file it links to in memory_secrets_file", w.shown)
	}
	return nil
}

// syncDir syncs the directory path is in, so the rename that put path's new content in place
// survives a power loss: without it, a filesystem that does not order a rename after its file's
// data can leave an empty file, which the broker's next read refuses.
func syncDir(path string) error {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// tempPrefix is the name every temporary copy of path starts with, beside it:
// ".<name>.agent-secrets-tmp-", a marker no editor's or person's file beside it carries (vim's
// swap file ".<name>.swp", a hand backup ".<name>.bak"), so removeStaleCopies removes only the
// copies a write made.
func tempPrefix(path string) string { return "." + filepath.Base(path) + ".agent-secrets-tmp-" }

// removeStaleCopies removes the temporary copies of path a write left, the regular files whose
// name starts with tempPrefix: a process killed between writing one and renaming it (SIGKILL, or
// create's second signal) skips its deferred removal, and each is a whole plaintext copy of the
// file. Only the lock's holder writes a copy, so under the lock any copy there is stale. A copy it
// cannot remove is left for the next write; a file of any other name beside path is never removed.
func removeStaleCopies(path string) {
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return
	}
	prefix := tempPrefix(path)
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasPrefix(e.Name(), prefix) {
			_ = os.Remove(filepath.Join(filepath.Dir(path), e.Name()))
		}
	}
}

// find is the index of the secret named id in secrets, -1 for none.
func find(secrets []Secret, id string) int {
	for i, s := range secrets {
		if s.Name == id {
			return i
		}
	}
	return -1
}

// tagEtag is tags as one comparable string, which a tag write is checked against.
func tagEtag(tags map[string]string) string {
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%q=%q;", k, tags[k])
	}
	return b.String()
}

// Identity is "memory store: <file>", the file as the broker's address lets it print.
func (w *Writer) Identity() string { return "memory store: " + w.shown }

// ChooseAnother says how to write another memory store.
func (w *Writer) ChooseAnother() string {
	return "choose another by pointing BROKER_MEMORY_SECRETS_FILE at another file"
}

// RerunPrefix is none: a rerun writes the same file.
func (w *Writer) RerunPrefix() string { return "" }

// PersonEmail refuses: the memory store signs in nobody.
func (w *Writer) PersonEmail(context.Context) (string, error) {
	return "", errors.New("the memory store signs in no person")
}

// AccessDenied and DefiniteRefusal are a call the memory store refused (ErrDenied), which it
// refuses before acting.
func (w *Writer) AccessDenied(err error) bool    { return errors.Is(err, ErrDenied) }
func (w *Writer) DefiniteRefusal(err error) bool { return errors.Is(err, ErrDenied) }

func (w *Writer) TagReadPermission() string   { return readPermission }
func (w *Writer) ValueReadPermission() string { return readPermission }

// Close holds nothing open.
func (w *Writer) Close() error { return nil }

// PrepareCreate is the create of id with tags, which the memory store makes with its value.
func (w *Writer) PrepareCreate(id string, tags map[string]string) secretstore.Create {
	return &create{w: w, id: id, tags: maps.Clone(tags)}
}

// create is one memory create: it checks the name in Begin and makes the secret, value and all,
// in Store.
type create struct {
	w    *Writer
	id   string
	tags map[string]string
	// state is where Store is (createIdle, createOpen, createSettled), which Unsettled reads while
	// Store may be in flight: a second signal ends the form without waiting for the call.
	state atomic.Int32
}

// Where a create's Store is.
const (
	// createIdle: Store has not begun, so the create has made nothing.
	createIdle int32 = iota
	// createOpen: Store has begun and may have written the secret, which its answer has not
	// settled: it is in flight, or it answered that it may hold the secret.
	createOpen
	// createSettled: Store answered, having written nothing or made the secret it says it made.
	createSettled
)

// heldName refuses a name the store holds, a secret scheduled for deletion included.
func heldName(id string) error {
	return secretstore.Failure{Call: "create", Words: "the memory store already holds a secret named " + id}
}

// Begin refuses a held name, before the value is read; it makes nothing.
func (c *create) Begin(context.Context) (secretstore.DiscardOutcome, error) {
	c.w.Store.mu.Lock()
	err := c.w.Store.follow()
	_, held := c.w.Store.secrets[c.id]
	c.w.Store.mu.Unlock()
	if err != nil {
		return secretstore.MadeNothing, err
	}
	if held {
		return secretstore.MadeNothing, heldName(c.id)
	}
	return secretstore.MadeNothing, nil
}

// Store makes the secret with value, unless another writer made one of its name meanwhile, under
// the writer's call deadline as every store's create call is. A call that ran out of time while
// another writer held the file's lock wrote nothing and says so; one whose answer is lost may or
// may not have made the secret, which the error and Unsettled say, naming the command that tells
// which.
func (c *create) Store(ctx context.Context, value string) error {
	c.state.Store(createOpen)
	ctx, cancel := c.w.deadline.Bound(ctx)
	defer cancel()
	lost, err := c.w.start(ctx, "create")
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%w; the memory store did not answer within %s, so the store may hold %s, made with its value, or no %s at all; %s says which",
				err, c.w.deadline, c.name(), c.name(), c.show())
		}
		c.state.Store(createSettled)
		return err
	}
	now := time.Now().UTC()
	written, err := c.w.edit(ctx, func(secrets []Secret) ([]Secret, error) {
		if find(secrets, c.id) >= 0 {
			return nil, heldName(c.id)
		}
		return append(secrets, Secret{Name: c.id, Tags: c.tags, Value: value, CreatedAt: &now}), nil
	})
	switch {
	case err != nil && !written:
		c.state.Store(createSettled)
		return err
	case err != nil:
		return fmt.Errorf("%w; %s", err, c.Unsettled())
	}
	c.w.didApply("create")
	if lost != nil {
		lost.Store(true)
		return lostAnswer("create")
	}
	c.state.Store(createSettled)
	return nil
}

// name is the NAME a session asks for the secret this create makes (policy.DisplayName).
func (c *create) name() string { return policy.DisplayName(c.w.prefix, c.id) }

// show is the command that says what the store holds of the secret, in backquotes.
func (c *create) show() string {
	return "`" + shellword.Command("", "secret", "show", c.name()) + "`"
}

// Discard has nothing to remove: Begin made nothing.
func (c *create) Discard(context.Context) (secretstore.DiscardOutcome, error) {
	return secretstore.MadeNothing, nil
}

// Unsettled names the secret Store may have made and the command that checks it, from the moment
// Store begins until it answers that it wrote nothing or made the secret; "" before and after.
func (c *create) Unsettled() string {
	if c.state.Load() != createOpen {
		return ""
	}
	return "the memory store may hold " + c.name() + "; check it with " + c.show()
}

// MadeBeforeValue is false: the memory store makes a secret with its value.
func (c *create) MadeBeforeValue() bool { return false }

// write runs one write of kind call under the writer's call deadline, as every store's write call
// is: it counts the call and answers what a test set for it (start), changes the file under its
// lock (edit), whose wait for another writer's lock ends with the deadline having written
// nothing, runs Options.Applied once the file changed, and answers lostAnswer where a test lost
// its answer.
func (w *Writer) write(ctx context.Context, call string, change func(secrets []Secret) ([]Secret, error)) error {
	ctx, cancel := w.deadline.Bound(ctx)
	defer cancel()
	lost, err := w.start(ctx, call)
	if err != nil {
		return err
	}
	if _, err := w.edit(ctx, change); err != nil {
		return err
	}
	w.didApply(call)
	if lost != nil {
		lost.Store(true)
		return lostAnswer(call)
	}
	return nil
}

// held is the index of the secret named id in secrets, which must be scheduled for deletion when
// deleted is set and not when it is unset; ErrNotFound otherwise.
func held(secrets []Secret, id string, deleted bool) (int, error) {
	i := find(secrets, id)
	if i < 0 || (secrets[i].DeletedAt != nil) != deleted {
		return 0, secretstore.ErrNotFound
	}
	return i, nil
}

// Set writes a new value of a secret the store holds.
func (w *Writer) Set(ctx context.Context, id, value string) error {
	return w.write(ctx, "set", func(secrets []Secret) ([]Secret, error) {
		i, err := held(secrets, id, false)
		if err != nil {
			return nil, err
		}
		secrets[i].Value = value
		return secrets, nil
	})
}

// CurrentTags reads a held secret's tags, with their etag and its source.
func (w *Writer) CurrentTags(ctx context.Context, id string) (secretstore.HeldTags, error) {
	ls, err := w.Describe(ctx, id, secretstore.ReadOptions{})
	if err != nil {
		return secretstore.HeldTags{}, err
	}
	return secretstore.HeldTags{Tags: ls.Tags, Etag: tagEtag(ls.Tags), Source: ls.Source}, nil
}

// SetTags writes tags, keeping every other tag, when the secret's tags are still the ones held
// was read with; another write since refuses it with ErrTagsChanged, writing nothing. check is
// unused: the memory store's tag write is conditional.
func (w *Writer) SetTags(ctx context.Context, id string, held secretstore.HeldTags, tags map[string]string, _ secretstore.TagCheck) error {
	return w.writeTags(ctx, id, held, func(t map[string]string) { maps.Copy(t, tags) })
}

// RemoveTags removes keys, keeping every other tag, on the same condition as SetTags.
func (w *Writer) RemoveTags(ctx context.Context, id string, held secretstore.HeldTags, keys []string, _ secretstore.TagCheck) error {
	return w.writeTags(ctx, id, held, func(t map[string]string) {
		for _, k := range keys {
			delete(t, k)
		}
	})
}

// writeTags applies change to the secret's tags when they still match etag; a lost answer leaves
// the tags unknown (secretstore.TagsUnknown).
func (w *Writer) writeTags(ctx context.Context, id string, heldTags secretstore.HeldTags, change func(map[string]string)) error {
	err := w.write(ctx, "tags", func(secrets []Secret) ([]Secret, error) {
		i, err := held(secrets, id, false)
		if err != nil {
			return nil, err
		}
		if tagEtag(secrets[i].Tags) != heldTags.Etag {
			return nil, secretstore.ErrTagsChanged
		}
		tags := maps.Clone(secrets[i].Tags)
		if tags == nil {
			tags = map[string]string{}
		}
		change(tags)
		secrets[i].Tags = tags
		return secrets, nil
	})
	if errors.Is(err, errAnswerLost) {
		return secretstore.TagsUnknown{Err: err}
	}
	return err
}

// Delete schedules the secret for deletion and answers the end of its recovery window,
// secretstore.RecoveryWindowDays from now as every store's is, so a local run prints the date a
// deployment's delete would.
func (w *Writer) Delete(ctx context.Context, id string) (time.Time, error) {
	now := time.Now().UTC()
	if err := w.write(ctx, "delete", func(secrets []Secret) ([]Secret, error) {
		i, err := held(secrets, id, false)
		if err != nil {
			return nil, err
		}
		secrets[i].DeletedAt = &now
		return secrets, nil
	}); err != nil {
		return time.Time{}, err
	}
	return now.AddDate(0, 0, secretstore.RecoveryWindowDays), nil
}

// Restore brings back a secret scheduled for deletion.
func (w *Writer) Restore(ctx context.Context, id string) error {
	return w.write(ctx, "restore", func(secrets []Secret) ([]Secret, error) {
		i, err := held(secrets, id, true)
		if err != nil {
			return nil, err
		}
		secrets[i].DeletedAt = nil
		return secrets, nil
	})
}
