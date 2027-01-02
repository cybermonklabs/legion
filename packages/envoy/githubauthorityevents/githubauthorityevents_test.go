package githubauthorityevents

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestDecodeReadsTheListenersAuthorityEnvelopes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		payload string
		want    Event
	}{
		{"a removal", `{"kind":"installation_repositories","action":"removed","installation_id":"2","account":"acme","repository_ids":"3130,7"}`,
			Event{Kind: "installation_repositories", Action: "removed", Delivery: "delivery-1", InstallationID: 2, Account: "acme", RepositoryIDs: []int64{3130, 7}}},
		{"an added list past the field bound", `{"kind":"installation_repositories","action":"added","installation_id":"2","account":"acme","repositories_truncated":"true"}`,
			Event{Kind: "installation_repositories", Action: "added", Delivery: "delivery-1", InstallationID: 2, Account: "acme", EveryRepository: true}},
		{"an unsuspension", `{"kind":"installation","action":"unsuspend","installation_id":"2","account":"acme","repository_ids":""}`,
			Event{Kind: "installation", Action: "unsuspend", Delivery: "delivery-1", InstallationID: 2, Account: "acme"}},
		{"a repository", `{"kind":"repository","action":"privatized","repo":"acme/widgets","repository_id":"3130"}`,
			Event{Kind: "repository", Action: "privatized", Delivery: "delivery-1", RepositoryIDs: []int64{3130}}},
	} {
		got, ok, err := Decode(listenerwire.Envelope{Source: "github", SourceEventID: "delivery-1", Payload: tc.payload})
		if err != nil || !ok || !IsKind(got.Kind) || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: Decode = %+v, %v, %v; want %+v", tc.name, got, ok, err, tc.want)
		}
	}
	if IsKind("pr") {
		t.Error("IsKind takes a pull request for an authority event")
	}
	if got, ok, err := Decode(listenerwire.Envelope{Source: "github", SourceEventID: "delivery-2",
		Payload: `{"kind":"pr","action":"opened","repo":"acme/widgets"}`}); ok || err != nil || !reflect.DeepEqual(got, Event{}) {
		t.Errorf("a pull request: Decode = %+v, %v, %v; want no event and no error", got, ok, err)
	}
	if got, ok, err := Decode(listenerwire.Envelope{Source: "github", SourceEventID: "delivery-3",
		Payload: `{"kind":"installation","action":"deleted","repository_ids":"1"}`}); ok || err == nil {
		t.Errorf("an installation event with no installation id: Decode = %+v, %v, %v; want an error", got, ok, err)
	}
}
