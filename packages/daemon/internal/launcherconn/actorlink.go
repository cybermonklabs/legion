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
// Closed gets each link accepted with actor frames when it ends while Links still holds it, so
// not a link that a newer link of its key replaced; a nil Closed takes none.
type Links struct {
	mu    sync.Mutex
	links map[string]*Link
	// Drain gets each launcher_drain that a link accepted with actor frames sends. It runs in the
	// link's reader. When it returns nil, the link answers launcher_drain_taken of the notice's ID,
	// and the launcher forgets the notice; an error leaves the notice with the launcher, which sends
	// it again on its next connection. A nil Drain takes no notice, so the launcher keeps each one.
	Drain  func(*Link, shimwire.LauncherDrain) error
	Closed func(*Link)
}

// NewLinks is a Links that holds no link.
func NewLinks() *Links {
	return &Links{links: map[string]*Link{}}
}

// Link is one machine's launcher link: authenticated by its runtime's resolver from the pod or
// actor PodUID names, it carries the daemon's requests and the launcher's answers.
type Link struct {
	links       *Links
	Key         string
	PodUID      string
	LauncherID  string
	Activation  string
	actorFrames bool

	mu      sync.Mutex
	conn    net.Conn
	write   *shimwire.Writer
	waiters map[string]chan shimwire.Frame
	closed  bool
	served  chan struct{}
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
	link := &Link{links: l, Key: key, PodUID: hello.PodUID, LauncherID: hello.LauncherID, Activation: hello.ActivationUID, actorFrames: actorFrames,
		waiters: map[string]chan shimwire.Frame{}, served: make(chan struct{})}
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
// take ends it: an adoption's answer always; a saved-report list, a drain and an answer to
// launcher_end_children only on a link accepted with actor frames.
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
		case shimwire.LauncherChildrenEnded:
			if !k.actorFrames || value.Validate() != nil {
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
	current := k.links.links[k.Key] == k
	if current {
		delete(k.links.links, k.Key)
	}
	closed := k.links.Closed
	k.links.mu.Unlock()
	if current && closed != nil && k.actorFrames {
		closed(k)
	}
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
// connection does.
func (k *Link) Adopt(ctx context.Context, frame shimwire.LauncherAdopt) (shimwire.LauncherAdoptResult, error) {
	k.sending.Lock()
	defer k.sending.Unlock()
	frame.ID = rand.Text()[:16]
	digest, err := FrameDigest(frame)
	if err != nil {
		return shimwire.LauncherAdoptResult{}, err
	}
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
		k.mu.Unlock()
	}
	return result, nil
}

// ErrNoActorFrames is the refusal of SavedList and EndChildren on a link whose acknowledgement
// carried no actor frames: its launcher would end the connection at the request.
var ErrNoActorFrames = errors.New("the launcher link was not acknowledged with actor frames, so it takes no actor request")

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

// EndChildren asks PID 1 of the actor, on its actor link, to end every other process of the
// activation activation, and waits for its answer until ctx ends or the connection does. PID 1
// exits at the receipt of the answer (ChildrenEndedTaken).
// Only an answer whose Ended is true and whose ActivationUID is activation says they ended.
func (k *Link) EndChildren(ctx context.Context, activation string) (shimwire.LauncherChildrenEnded, error) {
	if !k.actorFrames {
		return shimwire.LauncherChildrenEnded{}, ErrNoActorFrames
	}
	request := shimwire.LauncherEndChildren{ID: rand.Text(), ActivationUID: activation}
	if err := request.Validate(); err != nil {
		return shimwire.LauncherChildrenEnded{}, err
	}
	answer, err := k.request(ctx, request, request.ID)
	if err != nil {
		return shimwire.LauncherChildrenEnded{}, fmt.Errorf("launcher_end_children: %w", err)
	}
	result, ok := answer.(shimwire.LauncherChildrenEnded)
	if !ok {
		return shimwire.LauncherChildrenEnded{}, fmt.Errorf("launcher_end_children: answered by a %s frame", answer.FrameType())
	}
	return result, nil
}

// ChildrenEndedTaken tells PID 1 on the actor link that the daemon recorded the stop that its answer
// ended confirmed, so PID 1 exits. It writes launcher_children_ended_taken of the answer's ID and
// activation, until ctx ends.
func (k *Link) ChildrenEndedTaken(ctx context.Context, ended shimwire.LauncherChildrenEnded) error {
	if !k.actorFrames {
		return ErrNoActorFrames
	}
	receipt := shimwire.LauncherChildrenEndedTaken{ID: ended.ID, ActivationUID: ended.ActivationUID}
	if err := receipt.Validate(); err != nil {
		return err
	}
	k.mu.Lock()
	write, closed := k.write, k.closed
	k.mu.Unlock()
	if closed || write == nil {
		return errors.New("the launcher's link is closed")
	}
	if err := write.WriteFrameContext(ctx, receipt); err != nil {
		k.Close()
		return fmt.Errorf("launcher_children_ended_taken: %w", err)
	}
	return nil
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
