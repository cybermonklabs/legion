import sys; sys.path.insert(0,'/legion/scratch/tmp/impl/judge-prog/tools')
from b5lib import *
N='packages/envoy/internal/cipher/natslogin/'
sub('packages/envoy/internal/ciphertoken/login.go',
('''	// ErrNotTheLoginsAccount is a broker''','''	// ErrNoAnswer is a question that the broker did not answer in time, or that no time was left to ask.
	ErrNoAnswer error = &narrowerError{"brokertoken: the broker gave no answer in time", ErrBrokerUnreachable}
	// ErrNotTheLoginsAccount is a broker'''),
('fmt.Errorf("%w: no time is left to ask it", ErrBrokerUnreachable)','fmt.Errorf("%w: no time is left to ask it", ErrNoAnswer)'),
('''	status, _, body, err := r.ask(question.WithContext(asking))
	if err != nil {
		return Introspection{}, "", err
	}
''','''	status, _, body, err := r.ask(question.WithContext(asking))
	if err != nil {
		return Introspection{}, "", fmt.Errorf("%w: %w", ErrNoAnswer, err)
	}
'''))
sub('packages/envoy/internal/cipher/ends/ends.go',
('''// The parts of the cut that Looked and LastLook keep apart. PartHub is a look: it reads the open rows and asks the
// hub's servers about them. PartCopy is the broker's copying of the ends that stand in its own database.
const (
	PartHub  = "hub"
	PartCopy = "copy"
)
''','''// The parts of the cut that Looked and LastLook keep apart. PartHub is a look: it reads the open rows and asks the
// hub's servers about them. PartCopy is the broker's copying of the ends that stand in its own database.
const (
	PartHub  = "hub"
	PartCopy = "copy"
)

// The notes that the copies of the two programs leave for each other beside the parts of the cut, each written by every
// copy of which it holds. NoteProgram is a copy of envoy-login that answers and has passed its looks, also while the hub
// is away. NoteProgramAtHub and NoteProgramAtNewHub are one that stands in the queue of today's servers or of the new
// ones. NoteBroker is a broker that has stood in the queue of today's servers since its start, also while they are away,
// and NoteBrokerAtNewHub one that stands in the queue of the new ones. NoteInTime is a copy of envoy-login to which the
// broker has answered a question in the time of a sign-in.
const (
	NoteProgram         = "login-program"
	NoteProgramAtHub    = "login-program-at-hub"
	NoteProgramAtNewHub = "login-program-at-new-hub"
	NoteBroker          = "login-cipher"
	NoteBrokerAtNewHub  = "login-cipher-at-new-hub"
	NoteInTime          = "login-in-time"
)
'''))
sub(N+'login.go',
('''	// Program is the name that this program's decisions have in the log.
	Program string
}''','''	// Program is the name that this program's decisions have in the log.
	Program string
	// Callout is the name of the program's connections at the hub over which it answers, "" for the broker's.
	Callout string
}'''))
sub(N+'sets.go',
('''type Sets struct {
	today, native atomic.Pointer[natscallout.Service]
}
''','''type Sets struct {
	today, native atomic.Pointer[natscallout.Service]
	stood         atomic.Bool
}
'''),
('''// Holds is true while''','''// Stands is whether the process stands in the login's queue now, at today's servers and at the new ones.
func (s *Sets) Stands() (today, native bool) {
	stands := func(service *natscallout.Service) bool { return service != nil && service.LoginState().Level >= 0 }
	return stands(s.today.Load()), stands(s.native.Load())
}

// Stood is whether the process has stood in the queue of today's servers since its start, also where they are away now.
func (s *Sets) Stood() bool {
	today, _ := s.Stands()
	return today || s.stood.Load()
}

// Holds is true while'''),
('''func startFirst(ctx context.Context, login *Login, deps natscallout.Deps) (*natscallout.Service, error) {
	nats := login.options.NATS
	if nats.NativeURLs != nil {
		return login.start(ctx, calloutSettings(nats), deps)
	}
	return login.startDeciding(ctx, calloutSettings(nats), deps,''','''func startFirst(ctx context.Context, login *Login, deps natscallout.Deps) (*natscallout.Service, error) {
	settings := calloutSettings(login.options)
	if login.options.NATS.NativeURLs != nil {
		return login.start(ctx, settings, deps)
	}
	return login.startDeciding(ctx, settings, deps,'''),
('''func calloutSettings(nats config.NATSCallout) natscallout.Settings {
	return natscallout.Settings{
''','''func calloutSettings(options Options) natscallout.Settings {
	nats := options.NATS
	return natscallout.Settings{
		Name: options.Callout,
'''),
('	settings := calloutSettings(nats)\n','	settings := calloutSettings(login.options)\n'),
('''		login.logJoined(deps.Log, nats.URLs, level)
		answering()
	}()''','''		s.stood.Store(true)
		login.logJoined(deps.Log, nats.URLs, level)
		answering()
	}()'''))
sub(N+'cut.go',
('''type CutOptions struct {
	Login *Login
}''','''type CutOptions struct {
	Login *Login
	// Name is the name of the connections over which this program cuts.
	Name string
}'''),
('nats.Name("envoy-broker-connection-cut")','nats.Name(options.Name)'))
put(N+'notes.go','''package natslogin

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ends"
)

// NoteEvery is how often a program says anew what holds of it.
const NoteEvery = 5 * time.Second

// Notes are where the programs that decide the hub's sign-ins tell each other what holds of them.
func (l *Login) Notes() ends.Store {
	return ends.Store{Pool: l.Database.Pool, Schema: l.Database.Schema}
}

// KeepNotes stores every NoteEvery until ctx ends, once the database can be read, each note that holding then answers.
func (l *Login) KeepNotes(ctx context.Context, holding func() []string) {
	select {
	case <-l.Database.Ready():
	case <-ctx.Done():
		return
	}
	ticker := time.NewTicker(NoteEvery)
	defer ticker.Stop()
	for failing := false; ; {
		writing, cancel := context.WithTimeout(ctx, NoteEvery)
		var err error
		for _, note := range holding() {
			err = errors.Join(err, l.Notes().Looked(writing, note))
		}
		cancel()
		switch {
		case ctx.Err() != nil:
			return
		case err != nil && !failing:
			l.options.Log.Warn("the login cannot tell the other copies what holds of it until the database takes it", "error", err)
		case err == nil && failing:
			l.options.Log.Info("the login tells the other copies again what holds of it")
		}
		failing = err != nil
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
''')
