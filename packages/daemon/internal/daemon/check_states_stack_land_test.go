//go:build e2e

package daemon

import (
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/ciphertest"
)

const statesLandStack = "merge-bot-land"

func init() {
	registerStatesStack(statesLandStack, startStatesLand)
}

func startStatesLand(r *statesProof) {
	broker := ciphertest.NewMergeBotAccountSessionRig(r.t)
	broker.Upstream(strings.TrimPrefix(r.github.url, "http://"), http.HandlerFunc(r.github.serve))
	r.land = newStatesLandGitHub(r, broker)
	r.github.land = r.land
}

func (r *statesProof) appStartLand() time.Time {
	r.dispatch.stop()
	r.land.active.Store(true)
	broker := r.land.broker
	r.dispatch.env = append(r.dispatch.env,
		"DISPATCH_APP_ID=1",
		"DISPATCH_MERGE_BOT_MODES=acme/legion=land,acme/infra=land",
		"DISPATCH_MERGE_BOT_GROUP_SIZES=acme/legion=4,acme/infra=4",
		"DISPATCH_BROKER_URL="+broker.BrokerURL,
		"DISPATCH_BROKER_PROXY_URL="+broker.ProxyURL,
		"DISPATCH_BROKER_CA_FILE="+broker.CAFile,
		"DISPATCH_TEST_BROKER_IAM_URL="+broker.IAMURL,
		"GCE_METADATA_HOST="+broker.MetadataHost,
	)
	started := time.Now()
	r.dispatch.start()
	r.github.awaitReconcileToken(started, statesWait)
	return started
}
