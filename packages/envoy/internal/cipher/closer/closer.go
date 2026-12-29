package closer

import (
	"context"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

type Options struct {
	URL      string
	Login    []nats.Option
	Servers  []string
	Services []string
	Clock    clock.Clock
	Cut      func(Cut)
}

type Row struct {
	Number int64
	Label  string
	Cause  string
	Age    time.Duration
}

type Cut struct {
	Server       string
	Connection   uint64
	User         string
	Rows         []Row
	Unlabelled   bool
	PendingBytes int
	Err          error
}

type State string

const (
	Finished        State = "finished"
	Waiting         State = "waiting"
	ServerSilent    State = "server_silent"
	ServerUnnamed   State = "server_unnamed"
	ConnectionStays State = "connection_stays"
)

type Report struct {
	States  []State
	Silent  []string
	Unnamed []string
	Unheld  []string
	DialErr error
}

const (
	settle         = 5 * time.Second
	answerWait     = time.Second
	answerLife     = 15 * time.Minute
	triesPerServer = 5
	redialWait     = time.Second
	redialPause    = 30 * time.Second
)

type Closer struct {
	o    Options
	mu   sync.Mutex
	held map[string]*nats.Conn
}

func New(o Options) (*Closer, error) { return &Closer{o: o}, nil }

func (c *Closer) Run(ctx context.Context) { <-ctx.Done() }

func (c *Closer) Look(ctx context.Context, rows []Row) (Report, error) {
	return Report{States: make([]State, len(rows))}, nil
}

func (c *Closer) unheld() []string { return nil }
