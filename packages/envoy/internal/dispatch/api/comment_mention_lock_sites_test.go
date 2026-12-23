package api

type lockSite uint8

const (
	_ lockSite = iota
	lockSiteLane
	lockSiteRefresh
	lockSiteModel
	lockSiteOutsideTheModel
)

var mentionSenderLockSites = map[string]lockSite{
	"next": lockSiteLane, "claimKnown": lockSiteLane, "markTrying": lockSiteLane, "claimedDuring": lockSiteLane,
	"park": lockSiteLane, "reportLate": lockSiteLane,
	"refreshHeldClaims": lockSiteRefresh, "rereadUnsure": lockSiteRefresh,
	"enqueue": lockSiteModel, "unpark": lockSiteModel, "wait": lockSiteModel,
	"heldSamples": lockSiteOutsideTheModel,
}

const parkLockSite = "park"
