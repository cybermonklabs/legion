package api

// lockSite is whose goroutine calls a function of the mention sender that takes its lock
// (mentionSender.mu), as the sender claim model reads it (cmCaller).
type lockSite uint8

const (
	// lockSiteNone is a function the list does not name: the claim model panics if it takes the
	// lock, since a locked section the model does not know of would run outside every step.
	lockSiteNone lockSite = iota
	// lockSiteLane is a function only a lane goroutine calls (serve), each of whose locked
	// sections the model makes a step of its own.
	lockSiteLane
	// lockSiteRefresh is a function only the refresh calls (keepClaims), the same.
	lockSiteRefresh
	// lockSiteModel is a function only the model's own calls make (enqueue, retryLane, wait), which
	// take the lock as they come.
	lockSiteModel
	// lockSiteOutsideTheModel is a function the model never calls: the held gauges' read, which no
	// scrape makes in the model. It panics there, as an unnamed one does.
	lockSiteOutsideTheModel
)

// mentionSenderLockSites is every function of the package that takes the mention sender's lock,
// by whose goroutine calls it. The claim model reads a lock's caller off the stack by its
// function's name (cmCaller) and retryGate reads scheduleRetry's the same way (lockCaller, retryLockSite),
// so this list must name those functions as their frames name them: the code-rule analyzer
// senderlocks (internal/lint/senderlocks) holds it to the package's source in every vet run,
// where the model itself runs only in a target of its own (api_claim_model_test).
var mentionSenderLockSites = map[string]lockSite{
	"next": lockSiteLane, "claimKnown": lockSiteLane, "markTrying": lockSiteLane, "claimedDuring": lockSiteLane,
	"scheduleRetry": lockSiteLane, "reportLate": lockSiteLane,
	"refreshHeldClaims": lockSiteRefresh, "rereadUnsure": lockSiteRefresh,
	"enqueue": lockSiteModel, "retryLane": lockSiteModel, "wait": lockSiteModel,
	"heldSamples": lockSiteOutsideTheModel,
}

// retryLockSite is the function whose Lock retryGate holds at its gate: scheduleRetry, a lane's.
const retryLockSite = "scheduleRetry"
