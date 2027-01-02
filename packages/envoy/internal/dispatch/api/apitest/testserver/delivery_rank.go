//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	issueswire "github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func RequireDeliveryRank(t *testing.T, response *httptest.ResponseRecorder, project string, bands []issueswire.RankBand) issueswire.DeliveryRankDecision {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("rank decision: %d %s", response.Code, response.Body.String())
	}
	answer := apitest.DecodeStrict[issueswire.DeliveryRankDecision](t, response)
	if answer.Project != project || answer.Setting != string(deliveryrank.BoardRankAlone) || answer.ReadAt.IsZero() || !reflect.DeepEqual(answer.Bands, bands) {
		t.Fatalf("rank answer %s, want project %s, board_rank_alone, bands %+v and snapshot time", response.Body.String(), project, bands)
	}
	return answer
}

func PublishRankOrders(t *testing.T, database *store.Store) {
	t.Helper()
	publisher := DirectServer(core.Deps{Store: database, Events: events.NewBroker()})
	if err := api.ServerPublishRankOrdersForTest(publisher, t.Context()); err != nil {
		t.Fatalf("publish the orders that wait: %v", err)
	}
}

func RequirePublishedOrder(t *testing.T, handler http.Handler, database *store.Store, what, project string, count int, keys ...string) {
	t.Helper()
	PublishRankOrders(t, database)
	published := apitest.RankOrderPublications(t, database, project)
	if len(published) != count {
		t.Fatalf("after %s, %s holds %d order publications %+v, want %d", what, project, len(published), published, count)
	}
	if count == 0 {
		return
	}
	newest := published[count-1]
	if keys == nil {
		keys = []string{}
	}
	if !slices.Equal(newest.Payload.RankOrder.Keys, keys) {
		t.Errorf("after %s, %s published the order %v, want %v", what, project, newest.Payload.RankOrder.Keys, keys)
	}
	if newest.Notify || !slices.Equal(newest.Payload.Changed, []string{model.ProjectRankOrderField}) || newest.Payload.RankRevision != newest.Payload.RankOrder.Revision {
		t.Errorf("after %s, %s published %+v, want a quiet project.updated naming rank_order alone, its rank_revision the order's", what, project, newest)
	}
	if dispatch := (model.Actor{Kind: "system", ID: "dispatch"}); !reflect.DeepEqual(newest.Actor, dispatch) {
		t.Errorf("after %s, %+v published the order of %s, want %+v", what, newest.Actor, project, dispatch)
	}
	if count > 1 && newest.Payload.RankOrder.Revision <= published[count-2].Payload.RankOrder.Revision {
		t.Errorf("after %s, %s published revision %d after %d, want it advanced", what, project, newest.Payload.RankOrder.Revision, published[count-2].Payload.RankOrder.Revision)
	}
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/"+project+"/rank-order", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the rank order of %s: %d %s", project, response.Code, response.Body.String())
	}
	read := apitest.DecodeBody[issues.ProjectRankOrderAnswerForTest](t, response)
	if read.Project != project || read.Revision != newest.Payload.RankOrder.Revision || !slices.Equal(read.Keys, keys) {
		t.Errorf("after %s, the rank-order read of %s answered %+v, want revision %d and keys %v", what, project, read, newest.Payload.RankOrder.Revision, keys)
	}
}
