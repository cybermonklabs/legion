package accountgate_test

import (
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"

	"github.com/cybermonklabs/legion/packages/envoy/infra/accountgate"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/accountgatetest"
	command "github.com/cybermonklabs/legion/packages/envoy/infra/topology"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func (s *stack) makesStores(hash, list string) {
	s.stores = &accountgate.StoresJob{Namespace: accountgatetest.Namespace, Name: "example-stores", Image: accountgatetest.StoresImage, Hash: hash}
	s.StoresList = list
}

// A deploy fails where a reader, which one server alone knows, delivers to a subject that only the Job of
// this deploy gives to a store, one that the hub has or a new one. The same hub passes with the Job of
// before. The refusal names the store and counts the readers.
func TestAccountGateReadersOfAStoreToComeFailTheDeploy(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(accountgatetest.Accounts)
	const before = `{"stores": [{"name": "EXAMPLE_READ", "subjects": ["example-read.>"]}, {"name": "EXAMPLE_NONE", "subjects": []}]}`
	s.AddReader("example-reader-of-project-7", "example-later.machine-9")
	s.makesStores("first", before)
	s.requireCompared(text)
	s.storesJob("first", batchv1.JobComplete)
	s.requireNothing(text)

	for store, list := range map[string]string{
		"EXAMPLE_READ": `{"stores": [{"name": "EXAMPLE_READ", "subjects": ["example-read.>", "example-later.>"]}]}`,
		"EXAMPLE_NEW":  `{"stores": [{"name": "EXAMPLE_READ", "subjects": ["example-read.>"]}, {"name": "EXAMPLE_NEW", "subjects": ["example-later.*"]}]}`,
	} {
		s.makesStores("second", list)
		s.requireRefused(text, `store "`+store+`" of account "EXAMPLE_USERS": 1, of which 1 only after the deploy`, "envoy-infra census readers")
		require.Equal(t, 1, s.Jobs(), store)
	}

	s.makesStores("first", before)
	s.requireCompared(text)
}

// A release names some of its stores only to the one who asks for them, since not each hub has them: that of
// the webhook intake, and those of the other servers where a deployment has two sets. The deploy asks for all
// of them: a reader that one of them would take fails the deploy.
func TestAccountGateReadersOfStoresThatAreListedOnlyOnRequest(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(accountgatetest.Accounts)
	s.AddReader("example-reader-of-project-7", "$KV."+topology.WebhookHandledBucket+".machine-9")
	s.AddReader("example-reader-of-project-8", "$KV."+topology.SessionRecordsBucket+".machine-9")
	s.makesStores("first", "")
	s.BeforeJob = func(job *batchv1.Job, _ io.Writer) {
		_, words, _ := strings.Cut(job.Spec.Template.Spec.InitContainers[0].Command[2], "envoy-infra topology ")
		words, _, _ = strings.Cut(words, " > ")
		var list, stderr strings.Builder
		require.Zero(t, command.Command(t.Context(), strings.Fields(words), &list, &stderr), stderr.String())
		s.StoresList = list.String()
	}
	s.requireRefused(text,
		`store "KV_`+topology.WebhookHandledBucket+`" of account "EXAMPLE_USERS": 1, of which 1 only after the deploy`,
		`store "KV_`+topology.SessionRecordsBucket+`" of account "EXAMPLE_USERS": 1, of which 1 only after the deploy`)
}

// A stack without a Job that makes stores has no list. Its listeners make the stream of the notifications, in
// an account that holds it already. So a reader that this release's listeners give to that stream fails the
// deploy there, and on a hub without that stream it keeps nobody up.
func TestAccountGateReadersOfAStackWithoutAJobThatMakesStores(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(accountgatetest.Accounts)
	s.AddReader("example-reader-of-project-7", "notifications.agent.machine-9")
	s.requireCompared(text)
	s.AddStream("ENVOY_NOTIFICATIONS", "notifications.example.>")
	s.SetProof(natsproof.LayoutKey, "")
	s.requireRefused(text, `store "ENVOY_NOTIFICATIONS" of account "EXAMPLE_USERS": 1, of which 1 only after the deploy`)
}

// A deploy fails where the image of the Job that makes the stores gives no list of them, or the list of a
// release that does not print their subjects: nobody would know then which subjects the stores will take.
func TestAccountGateReadersNeedTheListOfTheStores(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(accountgatetest.Accounts)
	const older, none = "older than the field `subjects`", "gave no list of them"
	for _, row := range []struct{ list, says string }{
		{`{"stores": [{"name": "EXAMPLE_KEPT"}]}`, older},
		{`{"stores": [{"name": "EXAMPLE_KEPT", "subjects": null}]}`, older},
		{`{"stores": [{"name": "EXAMPLE_KEPT", "subjects": ["example-kept.>"]}, {"name": "EXAMPLE_READ"}]}`, older},
		{`{"stores": []}`, none},
		{`{"stores": [{"name": "EXAMPLE_KEPT", "subjects"`, none},
		{"", none},
	} {
		s.makesStores("first", row.list)
		s.requireRefused(text, row.says)
		require.Equal(t, 1, s.Jobs(), row.list)
	}
	s.makesStores("first", accountgatetest.StoresList)
	s.requireCompared(text)
}
