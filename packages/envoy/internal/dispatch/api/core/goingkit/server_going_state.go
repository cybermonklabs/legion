package goingkit

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// GoingPlans is what a subject below api/going reads of the command bar's runs, which api/going
// answers once the route table is registered: HideLostPlaces sets each place to nil whose person
// can no longer read something it names, and RefusedGoingPlans says, by run, whether the run's plan
// is hidden from caller or its read failed, so that a list leaves that plan out.
type GoingPlans interface {
	HideLostPlaces(ctx context.Context, reader model.Actor, places ...**goingrun.Context) error
	RefusedGoingPlans(ctx context.Context, caller model.Actor, runs []string) (map[string]bool, error)
}

type ServerGoingState struct {
	GoingV2            GoingCatalogue           `json:"-" dispatch:"private"`
	GoingAPI           goingapi.Catalogue       `json:"-" dispatch:"private"`
	GoingMounts        map[[2]string]bool       `json:"-" dispatch:"private"`
	GoingRunEvents     *GoingRunEventSignal     `json:"-" dispatch:"private"`
	AgentReads         http.Handler             `json:"-" dispatch:"private"`
	AgentReadRoutes    *http.ServeMux           `json:"-" dispatch:"private"`
	AgentListeners     duty.Work                `json:"-" dispatch:"private"`
	GoingReadSources   map[string]GoingReadRows `json:"-" dispatch:"private"`
	GoingWrites        *http.ServeMux           `json:"-" dispatch:"private"`
	GoingReaders       GoingRunReaders          `json:"-" dispatch:"private"`
	ShortCardSlotsOnce sync.Once                `json:"-" dispatch:"private"`
	ShortCardSlots     chan struct{}            `json:"-" dispatch:"private"`
	GoingCallsInUse    atomic.Int64             `json:"-" dispatch:"private"`
	AgentReading       AgentReadQueue           `json:"-" dispatch:"private"`
	GoingLines         GoingLineAnswers         `json:"-" dispatch:"private"`
	GoingPlans         GoingPlans               `json:"-" dispatch:"private"`
}
