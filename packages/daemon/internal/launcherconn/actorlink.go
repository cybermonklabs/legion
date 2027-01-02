package launcherconn

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// drainTakenBound bounds the write of launcher_drain_taken: a launcher that does not read it in that
// time keeps the notice, and the link ends.
const drainTakenBound = 10 * time.Second

// Links holds the launcher links of whole machines that say hello with no role: a warm pod's pool
// launcher, keyed by its Sandbox's name, or an actor's PID 1, keyed by the actor's UID. A link
// carries the daemon's adoptions and, on an actor's link, the daemon's saved-report lists and the
// launcher's drain. One runtime holds one Links, so the keys of a pool and of actors never meet.
type Links struct {
	mu    sync.Mutex
	links map[string]*Link
	// Drain gets each launcher_drain that a link accepted with actor frames sends. It runs in the
	// link's reader. When it returns nil, the link answers launcher_drain_taken of the notice's ID,
	// and the launcher forgets the notice; an error leaves the notice with the launcher, which sends
	// it again on its next connection. A nil Drain takes no notice, so the launcher keeps each one.
	Drain func(*Link, shimwire.LauncherDrain) error
}

// NewLinks is a Links that holds no link.
func NewLinks() *Links {
	return &Links{links: map[string]*Link{}}
}

// Link is one machine's launcher link: authenticated by its runtime's resolver from the pod or
// actor PodUID names, it carries the daemon's requests and the launcher's answers.
type Link struct {
	links         *Links
	Key           string
	PodUID        string
	LauncherID    string
	ActivationUID string
	AdoptedIssue  string
	actorFrames   bool
	probesImage   bool
	execsTests    bool
	adopted       chan struct{}
	done          chan struct{}

	mu      sync.Mutex
	conn    net.Conn
	write   *shimwire.Writer
	waiters map[string]chan shimwire.Frame
	closed  bool
	served  chan struct{}
	roles   []string
	// took is the digest of the last adoption the launcher answered OK on this connection.
	took [sha256.Size]byte
	// sending serializes adoptions on the connection: the launcher answers them one at a time.
	sending sync.Mutex
}

// Accept registers an authenticated link from the machine key, whose pod or actor is hello's
// PodUID; the newest replaces any earlier one, which is closed so its waiters fail. actorFrames is
// whether the hello's acknowledgement carries shimwire.LauncherHelloAck.ActorFrames: only then
// does the link take launcher_saved_list_result and launcher_drain.
func (l *Links) Accept(key string, hello shimwire.LauncherHello, actorFrames bool) *Link {
	link := &Link{links: l, Key: key, PodUID: hello.PodUID, LauncherID: hello.LauncherID, ActivationUID: hello.ActivationUID,
		AdoptedIssue: hello.AdoptedIssue, actorFrames: actorFrames, probesImage: actorFrames && hello.ProbesImage, execsTests: actorFrames && hello.ExecsTests,
		roles:   slices.Clone(hello.AdoptedRoles),
		waiters: map[string]chan shimwire.Frame{}, served: make(chan struct{}), adopted: make(chan struct{}), done: make(chan struct{})}
	l.mu.Lock()
	old := l.links[key]
	l.links[key] = link
	l.mu.Unlock()
	if old != nil {
		old.Close()
	}
	return link
}

// Link is the open link of the machine key from podUID, nil for none.
func (l *Links) Link(key, podUID string) *Link {
	l.mu.Lock()
	link := l.links[key]
	l.mu.Unlock()
	if link == nil || link.PodUID != podUID || link.Closed() {
		return nil
	}
	return link
}

// Await waits until the machine key has a link from podUID that its connection serves, and
// returns it.
func (l *Links) Await(ctx context.Context, key, podUID string) (*Link, error) {
	for {
		if link := l.Link(key, podUID); link != nil {
			select {
			case <-link.served:
				if !link.Closed() {
					return link, nil
				}
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(25 * time.Millisecond):
			}
			continue
		}
		select {
		case <-time.After(25 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// All is every open link, each once, in the order of their keys.
func (l *Links) All() []*Link {
	l.mu.Lock()
	defer l.mu.Unlock()
	links := make([]*Link, 0, len(l.links))
	for _, link := range l.links {
		links = append(links, link)
	}
	slices.SortFunc(links, func(a, b *Link) int {
		switch {
		case a.Key < b.Key:
			return -1
		case a.Key > b.Key:
			return 1
		}
		return 0
	})
	return links
}

// ServeLauncher reads the launcher's answers until the connection ends. A frame the link does not
// take ends it: an adoption's answer always; a saved-report list and a drain only on a link
// accepted with actor frames.
func (k *Link) ServeLauncher(conn net.Conn, reader *bufio.Reader, writer *shimwire.Writer) {
	k.mu.Lock()
	k.conn, k.write = conn, writer
	closed := k.closed
	if !closed {
		close(k.served)
	}
	k.mu.Unlock()
	defer k.Close()
	if closed {
		return
	}
	frames := shimwire.NewReader(reader)
	for {
		line, err := frames.ReadLine()
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			return
		}
		switch value := frame.(type) {
		case shimwire.LauncherAdoptResult:
			k.deliver(value.ID, value)
		case shimwire.LauncherSavedListResult:
			if !k.actorFrames {
				return
			}
			k.deliver(value.ID, value)
		case shimwire.LauncherProbeImageResult:
			if !k.probesImage {
				return
			}
			k.deliver(value.ID, value)
		case shimwire.LauncherTestExecResult:
			if !k.execsTests {
				return
			}
			k.deliver(value.ID, value)
		case shimwire.LauncherDrain:
			if !k.actorFrames || value.Validate() != nil {
				return
			}
			if drain := k.links.Drain; drain != nil && drain(k, value) == nil {
				taking, cancel := context.WithTimeout(context.Background(), drainTakenBound)
				err := writer.WriteFrameContext(taking, shimwire.LauncherDrainTaken{ID: value.ID})
				cancel()
				if err != nil {
					return
				}
			}
		default:
			return
		}
	}
}

func (k *Link) deliver(id string, frame shimwire.Frame) {
	k.mu.Lock()
	waiter := k.waiters[id]
	delete(k.waiters, id)
	k.mu.Unlock()
	if waiter != nil {
		waiter <- frame
		close(waiter)
	}
}

// Closed says whether the link has ended.
func (k *Link) Closed() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.closed
}

// Close ends the link: its waiters fail, its connection closes, and Links forgets it.
func (k *Link) Close() {
	k.mu.Lock()
	if k.closed {
		k.mu.Unlock()
		return
	}
	k.closed = true
	close(k.done)
	for _, waiter := range k.waiters {
		close(waiter)
	}
	k.waiters = nil
	conn := k.conn
	k.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	k.links.mu.Lock()
	if k.links.links[k.Key] == k {
		delete(k.links.links, k.Key)
	}
	k.links.mu.Unlock()
}

// TookDigest is whether the launcher's last OK answer on this connection was to an adoption of
// digest.
func (k *Link) TookDigest(digest [sha256.Size]byte) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.took == digest
}

// FrameDigest is the SHA-256 of frame's JSON with no id: two adoptions of the same files are one.
func FrameDigest(frame shimwire.LauncherAdopt) ([sha256.Size]byte, error) {
	frame.ID = ""
	encoded, err := json.Marshal(frame)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(encoded), nil
}

// Adopt sends frame under a fresh id and waits for the launcher's answer, until ctx ends or the
// connection does. The link's Roles take frame's roles before it is sent, since the launcher
// starts a role it adds once it has answered, and the role's hello may come before the answer.
func (k *Link) Adopt(ctx context.Context, frame shimwire.LauncherAdopt) (shimwire.LauncherAdoptResult, error) {
	k.sending.Lock()
	defer k.sending.Unlock()
	frame.ID = rand.Text()[:16]
	digest, err := FrameDigest(frame)
	if err != nil {
		return shimwire.LauncherAdoptResult{}, err
	}
	k.mu.Lock()
	for role := range frame.Roles {
		if !slices.Contains(k.roles, role) {
			k.roles = append(k.roles, role)
		}
	}
	k.mu.Unlock()
	answer, err := k.request(ctx, frame, frame.ID)
	if err != nil {
		return shimwire.LauncherAdoptResult{}, fmt.Errorf("launcher_adopt: %w", err)
	}
	result, ok := answer.(shimwire.LauncherAdoptResult)
	if !ok {
		return shimwire.LauncherAdoptResult{}, fmt.Errorf("launcher_adopt: answered by a %s frame", answer.FrameType())
	}
	if result.OK {
		k.mu.Lock()
		k.took = digest
		select {
		case <-k.adopted:
		default:
			close(k.adopted)
		}
		k.mu.Unlock()
	}
	return result, nil
}

// AwaitAdopted says whether the launcher answered an adoption OK on this connection: at once when it
// did, else once it does, and false when the connection or ctx ends first.
func (k *Link) AwaitAdopted(ctx context.Context) bool {
	select {
	case <-k.adopted:
		return true
	default:
	}
	select {
	case <-k.adopted:
		return true
	case <-k.done:
		return false
	case <-ctx.Done():
		return false
	}
}

// Roles are the roles the launcher serves: those its hello named, and those of every adoption sent
// on this connection. A launcher serves each role it adds for its actor's whole life.
func (k *Link) Roles() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.roles)
}

// ErrNoActorFrames is SavedList's refusal on a link whose acknowledgement carried no actor frames:
// its launcher would end the connection at the request.
var ErrNoActorFrames = errors.New("the launcher link was not acknowledged with actor frames, so it takes no launcher_saved_list")

// SavedList asks the actor's launcher for the saved reports with no final answer on its volume and
// waits for the list, until ctx ends or the connection does.
func (k *Link) SavedList(ctx context.Context) (shimwire.LauncherSavedListResult, error) {
	if !k.actorFrames {
		return shimwire.LauncherSavedListResult{}, ErrNoActorFrames
	}
	request := shimwire.LauncherSavedList{ID: rand.Text()}
	answer, err := k.request(ctx, request, request.ID)
	if err != nil {
		return shimwire.LauncherSavedListResult{}, fmt.Errorf("launcher_saved_list: %w", err)
	}
	result, ok := answer.(shimwire.LauncherSavedListResult)
	if !ok {
		return shimwire.LauncherSavedListResult{}, fmt.Errorf("launcher_saved_list: answered by a %s frame", answer.FrameType())
	}
	return result, nil
}

// ErrNoImageProbe is ProbeImage's refusal on a link whose launcher did not say in its hello that it
// takes launcher_probe_image, or whose acknowledgement carried no actor frames: its launcher would
// end the connection at the request.
var ErrNoImageProbe = errors.New("the actor's launcher did not say in its hello that it runs the image probe (probesImage), so it is sent no launcher_probe_image")

// ProbesImage says whether the link's launcher takes launcher_probe_image.
func (k *Link) ProbesImage() bool { return k.probesImage }

// ProbeImage asks the actor's launcher to run the image's own probe and waits for its answer,
// until ctx ends or the connection does.
func (k *Link) ProbeImage(ctx context.Context, request shimwire.LauncherProbeImage) (shimwire.LauncherProbeImageResult, error) {
	if !k.probesImage {
		return shimwire.LauncherProbeImageResult{}, ErrNoImageProbe
	}
	request.ID = rand.Text()
	answer, err := k.request(ctx, request, request.ID)
	if err != nil {
		return shimwire.LauncherProbeImageResult{}, fmt.Errorf("launcher_probe_image: %w", err)
	}
	result, ok := answer.(shimwire.LauncherProbeImageResult)
	if !ok {
		return shimwire.LauncherProbeImageResult{}, fmt.Errorf("launcher_probe_image: answered by a %s frame", answer.FrameType())
	}
	if err := result.Validate(); err != nil {
		return shimwire.LauncherProbeImageResult{}, fmt.Errorf("launcher_probe_image: %w", err)
	}
	return result, nil
}

// ErrNoTestExec is TestExec's refusal on a link whose launcher did not say in its hello that it
// runs launcher_test_exec, as only a launcher built with the testhooks tag does, or whose
// acknowledgement carried no actor frames.
var ErrNoTestExec = errors.New("the actor's launcher did not say in its hello that it runs launcher_test_exec (execsTests), as only a build with the testhooks tag does, so it is sent none")

// TestExec asks the actor's launcher, PID 1 of the actor, to run request's command, and waits
// for its answer until ctx ends or the connection does.
func (k *Link) TestExec(ctx context.Context, request shimwire.LauncherTestExec) (shimwire.LauncherTestExecResult, error) {
	if !k.execsTests {
		return shimwire.LauncherTestExecResult{}, ErrNoTestExec
	}
	request.ID = rand.Text()
	if err := request.Validate(); err != nil {
		return shimwire.LauncherTestExecResult{}, err
	}
	answer, err := k.request(ctx, request, request.ID)
	if err != nil {
		return shimwire.LauncherTestExecResult{}, fmt.Errorf("launcher_test_exec: %w", err)
	}
	result, ok := answer.(shimwire.LauncherTestExecResult)
	if !ok {
		return shimwire.LauncherTestExecResult{}, fmt.Errorf("launcher_test_exec: answered by a %s frame", answer.FrameType())
	}
	if err := result.Validate(); err != nil {
		return shimwire.LauncherTestExecResult{}, fmt.Errorf("launcher_test_exec: %w", err)
	}
	return result, nil
}

func (k *Link) request(ctx context.Context, frame shimwire.Frame, id string) (shimwire.Frame, error) {
	waiter := make(chan shimwire.Frame, 1)
	k.mu.Lock()
	if k.closed || k.write == nil {
		k.mu.Unlock()
		return nil, errors.New("the launcher's link is closed")
	}
	k.waiters[id] = waiter
	write := k.write
	k.mu.Unlock()
	if err := write.WriteFrameContext(ctx, frame); err != nil {
		k.Close()
		return nil, fmt.Errorf("send: %w", err)
	}
	select {
	case answer, ok := <-waiter:
		if !ok {
			return nil, errors.New("the launcher's link closed before its answer")
		}
		return answer, nil
	case <-ctx.Done():
		k.mu.Lock()
		if k.waiters != nil {
			delete(k.waiters, id)
		}
		k.mu.Unlock()
		return nil, ctx.Err()
	}
}
