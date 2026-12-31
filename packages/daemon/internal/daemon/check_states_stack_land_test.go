//go:build e2e

package daemon

import (
	"context"
	"fmt"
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
	broker := ciphertest.NewProcessAccountSessionRig(r.t, ciphertest.AccountSessionWriterAccount)
	broker.Upstream(strings.TrimPrefix(r.github.url, "http://"), http.HandlerFunc(r.github.serve))
	r.land = newStatesLandGitHub(r, broker)
	r.github.land = r.land
}

func (r *statesProof) appStartLand() time.Time {
	r.dispatch.stop()
	if _, err := r.dispatchDB.Exec(context.Background(),
		`delete from duty_passes where lease = 'merge-window-reconcile' or lease like 'merge-window-reconcile/%'`); err != nil {
		r.t.Fatalf("clear the window reconcile's served period: %v", err)
	}
	r.land.active.Store(true)
	broker := r.land.broker
	r.dispatch.env = append(r.dispatch.env,
		"DISPATCH_APP_ID=1",
		"DISPATCH_MERGE_BOT_MODES=acme/legion=land,acme/infra=land",
		"DISPATCH_MERGE_BOT_GROUP_SIZES=acme/legion=4,acme/infra=4",
		"ENVOY_MERGE_BOT_STAGING_WORKFLOW=ci.yaml",
		"ENVOY_MERGE_BOT_STAGING_VERDICT_JOB=ci-ok",
		"ENVOY_MERGE_BOT_STAGING_SINGLE_JOB=ci",
		"ENVOY_MERGE_BOT_OWN_CI_WORKFLOW=ci.yaml",
		"ENVOY_MERGE_BOT_OWN_CI_JOB=ci",
		"ENVOY_MERGE_BOT_OWN_CI_BUILD_STEP=Build and test",
		"DISPATCH_BROKER_URL="+broker.BrokerURL,
		"DISPATCH_BROKER_PROXY_URL="+broker.ProxyURL,
		"DISPATCH_BROKER_CA_FILE="+broker.CAFile,
		"DISPATCH_BROKER_SERVICE_ACCOUNT="+broker.Account,
		"DISPATCH_TEST_BROKER_IAM_URL="+broker.IAMURL,
		"GCE_METADATA_HOST="+broker.MetadataHost,
	)
	started := time.Now()
	r.dispatch.start()
	r.github.awaitReconcileToken(started, statesWait)
	r.appWait("land-rules-read", func() (bool, string) {
		reads := r.land.rulesReads.Load()
		return reads > 0, fmt.Sprintf("the window read the land rules %d times since the restart", reads)
	})
	return started
}
