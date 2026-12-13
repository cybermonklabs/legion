package daemon

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type storingPublisher struct {
	fakeRoleListener
	mu sync.Mutex
	holder string
	reason string
	attempts int
	during func()
}
func (p *storingPublisher) Publish(_ context.Context, topic, message string, payload any, key string) (string,error) {
	p.mu.Lock(); defer p.mu.Unlock(); p.attempts++
	if during:=p.during; during!=nil { p.during=nil; during() }
	return p.holder,fmt.Errorf("publish %s: %w",topic,notify.ErrNotDelivered{Reason:p.reason,Holder:p.holder,EventID:"evt-"+key})
}
func (p *storingPublisher) PublishKept(ctx context.Context, topic,message string,payload any,key string)(bool,error){ _,err:=p.Publish(ctx,topic,message,payload,key); return false,err }

func TestAStoredRoleMessageFinishesAfterItsSessionResumesWithoutAnotherPublish(t *testing.T) {
	t.Parallel()
	for name,payload:=range storedRows(t) {
		for _,same:=range []bool{true,false} {
			t.Run(fmt.Sprintf("%s/same-session-%t",name,same),func(t *testing.T){
				p:=&storingPublisher{holder:"ses-implementer",reason:notify.ReasonReceiptTimeout}; r,sup,pool:=hookRunner(t,p); sessionKeptClaim(t,sup,claim.RoleImplementer,supervise.StateIdle)
				enqueueOutbox(t,pool,r.records,mustOutboxRow(t,"LEGION-208",payload,time.Now().Add(-time.Minute))); drain(t,r)
				fresh,_:=newOutboxSupervisor(t,"legion",t.TempDir()); session:="ses-implementer"; if !same{session="other-session"}; sessionKeptClaimAt(t,fresh,claim.RoleImplementer,supervise.StateIdle,2,session); r.supervisor=fresh
				dueNow(t,pool); drain(t,r)
				wantAttempts,wantRows:=1,0; if !same{wantAttempts,wantRows=2,1}
				if p.attempts!=wantAttempts||rowsOf(t,pool,payload.OutboxKind())!=wantRows{t.Fatalf("publishes %d, rows %d, want %d/%d",p.attempts,rowsOf(t,pool,payload.OutboxKind()),wantAttempts,wantRows)}
			})
		}
	}
}

func TestACopyStoredWhileARelaunchLandsIsRecordedUnderThePublishingGeneration(t *testing.T) {
	t.Parallel()
	for name,payload:=range storedRows(t){t.Run(name,func(t *testing.T){
		p:=&storingPublisher{holder:"ses-implementer",reason:notify.ReasonReceiptTimeout}; r,sup,pool:=hookRunner(t,p); sessionKeptClaim(t,sup,claim.RoleImplementer,supervise.StateIdle)
		fresh,_:=newOutboxSupervisor(t,"legion",t.TempDir()); sessionKeptClaimAt(t,fresh,claim.RoleImplementer,supervise.StateIdle,2,"ses-implementer")
		p.during=func(){r.supervisor=fresh}
		enqueueOutbox(t,pool,r.records,mustOutboxRow(t,"LEGION-208",payload,time.Now().Add(-time.Minute))); drain(t,r)
		var storedFor string;var generation uint64
		if err:=pool.QueryRow(context.Background(),"select stored_for,stored_generation from outbox where kind=$1",string(payload.OutboxKind())).Scan(&storedFor,&generation);err!=nil{t.Fatal(err)}
		if storedFor!="ses-implementer"||generation!=1{t.Fatalf("stored copy %s/%d, want publishing session/generation 1",storedFor,generation)}
		dueNow(t,pool);drain(t,r)
		if p.attempts!=1||rowsOf(t,pool,payload.OutboxKind())!=0{t.Fatalf("duplicate publish %d, rows %d",p.attempts,rowsOf(t,pool,payload.OutboxKind()))}
	})}
}

func TestAnUnstoredCopyIsRetriedAfterARestart(t *testing.T){
	t.Parallel()
	for name,payload:=range storedRows(t){t.Run(name,func(t *testing.T){
		p:=&storingPublisher{holder:"ses-implementer",reason:"delivery_failed"};r,sup,pool:=hookRunner(t,p);sessionKeptClaim(t,sup,claim.RoleImplementer,supervise.StateIdle)
		enqueueOutbox(t,pool,r.records,mustOutboxRow(t,"LEGION-208",payload,time.Now().Add(-time.Minute)));drain(t,r)
		fresh,_:=newOutboxSupervisor(t,"legion",t.TempDir());sessionKeptClaimAt(t,fresh,claim.RoleImplementer,supervise.StateIdle,2,"ses-implementer");r.supervisor=fresh
		dueNow(t,pool);drain(t,r);if p.attempts!=2||rowsOf(t,pool,payload.OutboxKind())!=1{t.Fatalf("unstored publish %d, rows %d",p.attempts,rowsOf(t,pool,payload.OutboxKind()))}
	})}
}
