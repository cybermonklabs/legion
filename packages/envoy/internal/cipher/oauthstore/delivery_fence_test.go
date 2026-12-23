package oauthstore_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// Drive the actual Postgres journal; removing the duplicate guard or changing
// the fence update to include accepted/other-Pod rows fails these assertions.
func TestTheFenceSettlesOnlyPendingPromisesFromTheExactPod(t *testing.T) {
	s,pool := newStore(t)
	ctx := t.Context()
	const owner = "listener"
	const fencer = "system:serviceaccount:fixture:listener-fencer"
	pod := identity.PodIdentity{IssuerURL: "https://fixture.invalid", Namespace: "fixture", Name: "listener-one", UID: "fixture-pod-one", Account: "system:serviceaccount:fixture:listener"}
	other := identity.PodIdentity{IssuerURL: pod.IssuerURL, Namespace: pod.Namespace, Name: "listener-two", UID: "fixture-pod-two", Account: pod.Account}
	add := func(p identity.PodIdentity) string {
		t.Helper()
		id := uuid.NewString()
		_,err := pool.Exec(ctx,`insert into oauth_delivery_publishers (id,owner_listener,pod_issuer,pod_namespace,pod_name,pod_uid,pod_account,pod_container)
			values ($1,$2,$3,$4,$5,$6,'system:serviceaccount:fixture:listener','listener')`,id,owner,p.IssuerURL,p.Namespace,p.Name,p.UID)
		if err != nil { t.Fatal(err) }
		return id
	}
	a,b := add(pod),add(other)
	registration := uuid.NewString()
	key := func(seq uint64) oauthwire.DeliveryWriteKey {
		return oauthwire.DeliveryWriteKey{Registration:registration,Stream:"test-stream",Sequence:seq,Transport:"nats",Variant:"frame"}
	}
	begin := func(publisher string, who identity.PodIdentity, seq uint64, project string, want oauthwire.DeliveryDisposition) string {
		t.Helper()
		attempt := uuid.NewString()
		got,err := s.BeginPublicDelivery(ctx,publisher,owner,who,attempt,key(seq),map[string]int64{project:0})
		if err != nil || got != want { t.Fatalf("begin %d = %q, %v; want %q",seq,got,err,want) }
		return attempt
	}
	settle := func(publisher string, who identity.PodIdentity, attempt string, state oauthwire.DeliveryDisposition) {
		t.Helper()
		if err := s.SettlePublicDelivery(ctx,publisher,owner,who,attempt,state); err != nil { t.Fatal(err) }
	}
	hold := begin(a,pod,1,"P",oauthwire.DeliveryAdmitted)
	written := begin(a,pod,2,"P",oauthwire.DeliveryAdmitted)
	known := begin(a,pod,3,"P",oauthwire.DeliveryAdmitted)
	settle(a,pod,known,oauthwire.DeliveryAccepted)
	foreign := begin(b,other,4,"Q",oauthwire.DeliveryAdmitted)
	begin(b,other,2,"P",oauthwire.DeliveryPending)
	canceled := begin(a,pod,5,"P",oauthwire.DeliveryAdmitted)
	settle(a,pod,canceled,oauthwire.DeliveryUnsent)
	begin(a,pod,5,"P",oauthwire.DeliveryAdmitted)
	check := func(project string,ready bool) {
		t.Helper()
		got,err := s.ClosePublicDelivery(ctx,project,1)
		if err != nil || got != ready { t.Fatalf("close %s = %t, %v; want %t",project,got,err,ready) }
	}
	check("P",false)
	target,err := s.FenceDeliveryPod(ctx,a,pod.IssuerURL,pod.Namespace,fencer,nil)
	if err != nil || target.Fenced || target.Target.UID != pod.UID { t.Fatalf("retire = %+v %v",target,err) }
	check("P",false)
	if _,err := s.BeginPublicDelivery(ctx,a,owner,pod,uuid.NewString(),key(10),map[string]int64{"unused":0}); !errors.Is(err,oauthstore.ErrPublicDeliveryClosed) { t.Fatalf("retired publisher could begin: %v",err) }
	receipt := journalStopReceipt(t,target.Target)
	bad := receipt
	bad.RunningID = "containerd://old"
	if _,err := s.FenceDeliveryPod(ctx,a,pod.IssuerURL,pod.Namespace,fencer,&bad); !errors.Is(err,oauthstore.ErrDeliveryFenceRefused) { t.Fatalf("stale stop = %v",err) }
	check("P",false)
	fenced,err := s.FenceDeliveryPod(ctx,a,pod.IssuerURL,pod.Namespace,fencer,&receipt)
	if err != nil || !fenced.Fenced { t.Fatalf("valid fence = %+v, %v",fenced,err) }
	check("P",true)
	check("Q",false)
	for attempt,want := range map[string]string{hold:"fenced_unknown",written:"fenced_unknown",known:"accepted",foreign:"pending"} {
		var got string
		if err := pool.QueryRow(ctx,`select disposition from oauth_delivery_promises where id = $1`,attempt).Scan(&got); err != nil || got != want { t.Fatalf("disposition %s = %q %v; want %q",attempt,got,err,want) }
	}
	if err := s.SettlePublicDelivery(ctx,a,owner,pod,written,oauthwire.DeliveryAccepted); !errors.Is(err,oauthstore.ErrPublicDeliveryClosed) { t.Fatalf("fenced promise rewritten after retirement: %v",err) }
	alt := key(2)
	alt.Variant = "notice"
	got,err := s.BeginPublicDelivery(ctx,b,owner,other,uuid.NewString(),alt,map[string]int64{"P":2})
	if err != nil || got != oauthwire.DeliveryFencedUnknown { t.Fatalf("fenced source retried as notice: %q %v",got,err) }
	settle(b,other,foreign,oauthwire.DeliveryAccepted)
	check("Q",true)
}

func journalStopReceipt(t *testing.T,target oauthwire.DeliveryFenceTarget) oauthwire.DeliveryFenceReceipt {
	t.Helper()
	makePod := func(version,deletion,phase,state string) oauthwire.FencePod {
		var p oauthwire.FencePod
		err := json.Unmarshal(fmt.Appendf(nil,`{"metadata":{"namespace":%q,"name":%q,"uid":%q,"resourceVersion":%q%s},"spec":{"serviceAccountName":"listener","containers":[{"name":"listener"}]},"status":{"phase":%q,"containerStatuses":[{"name":"listener","containerID":"containerd://runtime","state":%s}]}}`,target.Namespace,target.Name,target.UID,version,deletion,phase,state),&p)
		if err != nil { t.Fatal(err) }
		return p
	}
	grace := `,"deletionTimestamp":"2000-01-01T00:00:00Z","deletionGracePeriodSeconds":30`
	terminated := `{"terminated":{"containerID":"containerd://runtime"}}`
	r := oauthwire.DeliveryFenceReceipt{
		StartVersion:"10",InitialBookmark:"11",Grace:30,DeleteHTTP:200,NotFoundHTTP:404,RunningID:"containerd://runtime",
		Running:makePod("10","","Running",`{"running":{}}`),Terminating:makePod("12",grace,"Running",`{"running":{}}`),
		Terminal:makePod("13",grace,"Succeeded",terminated),Deleted:makePod("14",grace,"Succeeded",terminated),
	}
	r.DeleteResponse = r.Terminating.FencePodMetadata
	return r
}
