package daemon

//ci:reads tests/models/role-delivery The replay imports the delivery protocol and its deterministic input modules.

import (
 "context"
 "fmt"
 "math/big"
 "net/http/httptest"
 "strings"
 "testing"
 "time"

 "github.com/jackc/pgx/v5"
 "github.com/sjawhar/envoy/modelreplay"
 "github.com/sjawhar/legion/daemon/internal/claim"
 "github.com/sjawhar/legion/daemon/internal/config"
 "github.com/sjawhar/legion/daemon/internal/dispatch"
 "github.com/sjawhar/legion/daemon/internal/intake"
 "github.com/sjawhar/legion/daemon/internal/notify"
 "github.com/sjawhar/legion/daemon/internal/phase"
 "github.com/sjawhar/legion/daemon/internal/record"
 "github.com/sjawhar/legion/daemon/internal/store"
 "github.com/sjawhar/legion/daemon/internal/supervise"
 "github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestRoleDeliveryModelAgreesWithTheCode(t *testing.T) {
 t.Parallel()
 cases := []struct{name, module string; steps int}{
  {"role_no_wake", "replay_role_no_wake", 3},
  {"role_publish", "replay_role_publish", 2},
  {"role_wake", "replay_role_wake", 4},
  {"hook_line", "replay_hook_line", 4},
  {"gate", "replay_gate", 3},
  {"status_retry", "replay_status_retry", 8},
  {"status_bound", "replay_status_bound", 7},
  {"controller_bound", "replay_controller_bound", 5},
  {"controller_identity", "replay_controller_identity", 3},
  {"leave", "replay_leave", 1},
  {"review_ci", "replay_review", 1},
  {"check_message", "replay_check_message", 1},
 }
 for _, tc := range cases {
  t.Run(tc.name,func(t *testing.T){
   traces := modelreplay.Quint(t).Run(t,modelreplay.RunOptions{
    Main:"tests/models/role-delivery/replay.qnt", Module:tc.module,
    Seed:"0x626602", Traces:1, Samples:1, Steps:tc.steps,
   })
   rig := newDeliveryReplay(t,tc.name)
   for _, trace := range traces {
    if len(trace.States)!=tc.steps+1 {t.Fatalf("replay input did not run to its end: %d states, want %d",len(trace.States),tc.steps+1)}
    modelreplay.Replay(t,trace,func(s modelreplay.State)error{
     world := deliveryReplayRecord(t,deliveryReplayVar(t,s,"w"))
     event := deliveryReplayRecord(t,deliveryReplayVar(t,s,"last"))
     if s.Index != 0 {
      if err := rig.apply(event,s.Index); err != nil {return err}
     }
     return rig.compare(world,event)
    })
   }
  })
 }
 deliverySharedPaths(t)
}

type deliveryReplay struct {
 t *testing.T
 name string
 real *priorityWakeRig
 worker supervise.Claim
 listener *controllerRoleListener
 ids map[int]int64 // Model row identity -> the production row's generated id, not modeled state.
}

func newDeliveryReplay(t *testing.T,name string)*deliveryReplay {
 t.Helper()
 r:=newPriorityWakeRig(t)
 state:=supervise.StateIdle
 if name=="leave" {state=supervise.StateWorking}
 c:=r.seed(state)
 // Model init holds a slot. The hook's slot-off event releases it through the real store.
 if err:=store.Transact(t.Context(),r.pool,func(ctx context.Context,tx pgx.Tx)error{
  return r.records.PutSlot(ctx,tx,record.Slot{Issue:c.Issue,Index:1,AdmittedAt:r.clock.Now()})
 });err!=nil {t.Fatal(err)}
 listener:=newControllerRoleListener()
 listener.answer(c.Session,notify.StateLive)
 server:=httptest.NewServer(listener)
 t.Cleanup(server.Close)
 r.runner.notices=notify.New(server.URL,"")
 r.runner.tokens=outboxTokens{}
 r.runner.stateDir=t.TempDir()
 // A real outbox status executor reads this boundary and receives a 503 on every write.
 r.runner.dispatch=&blockingDispatch{issue:dispatch.Issue{Key:c.Issue,Status:"todo"},fail:&dispatch.Error{Status:503,Code:"UNAVAILABLE"}}
 if name=="review_ci" {
  if err:=store.Transact(t.Context(),r.pool,func(ctx context.Context,tx pgx.Tx)error{
   return r.records.PutPullRequest(ctx,tx,record.PullRequest{Issue:c.Issue,Repo:"acme/widgets",Number:42,
    Branch:"legion/"+c.Issue,Base:"main",HeadSHA:"current-head",State:"open"})
  });err!=nil {t.Fatal(err)}
 }
 if name=="gate" {
  approved:=3
  if err:=store.Transact(t.Context(),r.pool,func(ctx context.Context,tx pgx.Tx)error{
   return r.records.PutGate(ctx,tx,record.DesignGate{Issue:c.Issue,Step:record.DesignStepSpec,ArtifactID:"model-delivery-spec",
    LatestVersion:approved,ApprovedVersion:&approved,ApprovedMark:record.EventMark{Seq:10},EverOpened:true})
  });err!=nil {t.Fatal(err)}
 }
 if name=="check_message" {
  machine,_:=r.sup.Machine(c.Token)
  if err:=machine.Handle(t.Context(),supervise.RequestSuspend{Claim:c.Token,By:supervise.SuspendedByDaemon,Reason:"between production-check looks"});err!=nil {t.Fatal(err)}
  until:=r.clock.Now().Add(24*time.Hour)
  next:=r.clock.Now().Add(6*time.Hour)
  if err:=store.Transact(t.Context(),r.pool,func(ctx context.Context,tx pgx.Tx)error{
   issue,err:=r.records.Issue(ctx,tx,c.Issue);if err!=nil{return err}
   issue.Phase,issue.Status,issue.LingerUntil=phase.Done,"done",&until
   if err:=r.records.PutIssue(ctx,tx,*issue);err!=nil{return err}
   return r.records.PutProductionCheck(ctx,tx,record.ProductionCheck{Issue:c.Issue,Tree:c.Tree,Project:"LEGION",Repo:"acme/widgets",Number:42,
    MergeSHA:"merged-head",OpenedAt:r.clock.Now(),BoundAt:until,Looks:1,LookOpen:false,LookWakeAt:&next,LastWakeKind:"merge"})
  });err!=nil {t.Fatal(err)}
 }
 return &deliveryReplay{t:t,name:name,real:r,worker:c,listener:listener,ids:make(map[int]int64)}
}

func (d *deliveryReplay) apply(e modelreplay.Record,index int)error {
 t,r,c:=d.t,d.real,d.worker
 ctx:=t.Context()
 name:=e["name"].(string)
 machine,_:=r.sup.Machine(c.Token)
 engine:=workflow.New(r.records,workflow.Config{Project:"LEGION",Repositories:testRepositories,
  Steps:config.DesignGateRootIssues.Steps(),Linger:24*time.Hour,Clock:r.clock.Now},quietLogger())
 switch name {
 case "release":
  return machine.Handle(ctx,supervise.RequestSuspend{Claim:c.Token,By:supervise.SuspendedByReleased,Reason:"model's idle release"})
 case "wake":
  r.report(c,intake.ListenerWakeRole)
 case "slot-off":
  return store.Transact(ctx,r.pool,func(ctx context.Context,tx pgx.Tx)error{return r.records.ReleaseSlot(ctx,tx,c.Issue)})
 case "write":
  var payload record.OutboxPayload
  switch {
  case strings.HasPrefix(d.name,"status"):
   payload=record.OrdinaryStatusWrite("in_progress","todo","")
  case strings.HasPrefix(d.name,"controller"):
   payload=record.ControllerNotice{Kind:"held",Role:claim.RolePlanner,Phase:phase.Planning}
  default:
   payload=record.RoleMessage{Role:string(c.Token),Body:"CI settled at current-head"}
  }
  row:=mustOutboxRow(t,c.Issue,payload,r.clock.Now())
  row.CreatedAt=r.clock.Now() // The real DB otherwise supplies a clock unrelated to the rig's.
  enqueueOutbox(t,r.pool,r.records,row)
  var id int64
  if err:=r.pool.QueryRow(ctx,"select id from outbox where issue=$1 and kind=$2 order by id desc limit 1",c.Issue,string(payload.OutboxKind())).Scan(&id);err!=nil{return err}
  d.ids[0]=id
 case "move-back":
  row:=mustOutboxRow(t,c.Issue,record.HookPrompt{Hook:"work-back",Role:claim.RoleImplementer,From:phase.Accepting,To:phase.Implementing,Count:1,Prompt:"Read the move back before working."},r.clock.Now())
  row.CreatedAt=r.clock.Now()
  enqueueOutbox(t,r.pool,r.records,row)
  var id int64
  if err:=r.pool.QueryRow(ctx,"select id from outbox where issue=$1 and kind='hook_prompt'",c.Issue).Scan(&id);err!=nil{return err}
  d.ids[0]=id
  enqueueOutbox(t,r.pool,r.records,mustOutboxRow(t,c.Issue,record.SuperviseRequest{Op:"start",Role:c.Role,Tree:c.Tree,Phase:phase.Implementing,Generation:1,NeedsSlot:true},r.clock.Now()))
 case "tick":
  r.clock.advance(30*time.Minute)
 case "controller-register":
  registerProjectControllerAs(t,r.pool.Config().ConnString(),"legion","ses_controller")
 case "architect-up":
  token:=mustClaimToken(t,c.Issue,claim.RoleArchitect)
  if _,_,err:=r.sup.Create(ctx,supervise.Claim{Token:token,Project:"legion",Tree:c.Tree,Issue:c.Issue,Role:claim.RoleArchitect,
   State:supervise.StateIdle,Generation:1,ServingGeneration:1,Session:"ses_architect"},"");err!=nil{return err}
  d.listener.answer("ses_architect",notify.StateLive)
 case "close":
  _,err:=intake.ApplyFact(ctx,r.pool,"dispatch",fmt.Sprintf("model-close-%d",index),intake.DispatchArtifact{
   Key:c.Issue,ArtifactID:"model-delivery-spec",Kind:intake.DispatchArtifactChangesRequested,Version:3,
   Reason:"Name the rollback path",Actor:dispatch.Actor{Kind:"user",ID:"alice"},Mark:record.EventMark{Seq:11,At:r.clock.Now()}},engine)
  return err
 case "leave":
  _,err:=intake.ApplyFact(ctx,r.pool,"dispatch",fmt.Sprintf("model-leave-%d",index),intake.DispatchIssue{Key:c.Issue,ResolvedRepo:"acme/widgets",Seq:6,
   Type:"issue.updated",Status:"backlog",Title:c.Issue,Rank:"U"},engine)
  return err
 case "review":
  _,err:=intake.ApplyFact(ctx,r.pool,"github",fmt.Sprintf("model-review-%d",index),intake.PullRequestReview{Repo:"acme/widgets",Number:42,ID:7,
   State:"commented",Author:"ci-review[bot]",Body:"Review body for the branch holder",CommitID:"reviewed-old-head",HeadSHA:"current-head",SubmittedAt:r.clock.Now()},engine)
  return err
 case "message":
  r.report(c,intake.ListenerWakeAgent)
 case "run":
  // A backoff shorter than one half-hour tick is a scheduler opportunity, not a missing
  // half-hour of model time. Advance to the real row's next_at before taking that opportunity.
  rowIndex:=int(deliveryReplayInt(e["row"]))
  if id,ok:=d.ids[rowIndex];ok {
   var at time.Time
   if err:=r.pool.QueryRow(ctx,"select next_at from outbox where id=$1",id).Scan(&at);err==nil && at.After(r.clock.Now()) && at.Sub(r.clock.Now())<time.Minute {
    r.clock.advance(at.Sub(r.clock.Now()))
   }
  }
  if e["answer"]=="ok" {d.listener.answer(c.Session,notify.StateLive)}
  return r.runner.RunOnce(ctx)
 default:return fmt.Errorf("replay has no production input for %q",name)
 }
 return nil
}

func (d *deliveryReplay) compare(w,e modelreplay.Record)error {
 r,t:=d.real,d.t
 rows:=w["rows"].(modelreplay.List)
 // Discover only generated identity after the write; row outcomes always come from PostgreSQL.
 if d.ids[0]==0 {
  var id int64
  if err:=r.pool.QueryRow(t.Context(),"select id from outbox where issue=$1 and kind in ('role_message','dispatch_status','controller_notice','hook_prompt') and (kind<>'role_message' or payload->>'role'=$2) order by id limit 1",d.worker.Issue,string(d.worker.Token)).Scan(&id);err==nil {d.ids[0]=id}
 }
 var notices int
 if err:=r.pool.QueryRow(t.Context(),"select count(*) from outbox where issue=$1 and kind='notice' and payload->>'kind'='wait_bound'",d.worker.Issue).Scan(&notices);err!=nil{return err}
 var wantNotices int
 for _,v:=range rows {row:=v.(modelreplay.Record);if row["kind"]=="wait_bound" && row["live"]==true {wantNotices++}}
 t.Logf("input=%v/%v rows=%v wait-bound-notices=%d publishes=%d",e["name"],e["answer"],d.ids,notices,len(d.listener.publishes()))
 if notices!=wantNotices {return fmt.Errorf("wait_bound rows: Go %d, model %d",notices,wantNotices)}
 model:=rows[0].(modelreplay.Record)
 kind:=model["kind"].(string)
 if kind!="" && kind!="leave" && kind!="review" {
  var count,attempts int
  var next time.Time
  if err:=r.pool.QueryRow(t.Context(),"select count(*),coalesce(max(attempts),0),coalesce(max(next_at),$2) from outbox where id=$1",d.ids[0],r.clock.Now()).Scan(&count,&attempts,&next);err!=nil{return err}
  want:=0;if model["live"]==true {want=1}
  if count!=want {return fmt.Errorf("%s rows: Go %d, model %d",kind,count,want)}
  if count>0 && attempts!=int(deliveryReplayInt(model["attempts"])) {return fmt.Errorf("%s attempts: Go %d, model %v",kind,attempts,model["attempts"])}
  if kind=="dispatch_status" && e["name"]=="run" && e["answer"]=="503" && next.Sub(r.clock.Now())!=time.Duration(deliveryReplayInt(model["delay"]))*time.Second {
   return fmt.Errorf("Dispatch retry delay: Go %s, model %vs",next.Sub(r.clock.Now()),model["delay"])
  }
  if model["end"]=="published" && kind=="role_message" {
   got:=d.listener.publishes()
   if len(got)!=1 || got[0].Topic!=notify.RoleTopicPrefix+string(d.worker.Token) || got[0].DedupeKey!=record.OutboxKey(d.ids[0]) || got[0].Keep==nil || *got[0].Keep {
    return fmt.Errorf("role publication: Go %+v, model one role-topic publication, row key, keep=false",got)
   }
  }
  if model["logged"]==true && !strings.Contains(r.logged.String(),"wait_bound") && !strings.Contains(r.logged.String(),"wait bound") {
   return fmt.Errorf("controller's bound log/state effect: Go has none; model logged=true; logs=%s",r.logged.String())
  }
 }
 if kind=="leave" || kind=="review" {
  var matching int
  query:="select count(*) from outbox where issue=$1 and kind not like 'state_%' and (payload::text like '%stop now%' or kind in ('leave','leave_message'))"
  if kind=="review" {query="select count(*) from outbox where issue=$1 and kind not like 'state_%' and payload::text like '%Review body for the branch holder%'"}
  if err:=r.pool.QueryRow(t.Context(),query,d.worker.Issue).Scan(&matching);err!=nil{return err}
  if matching!=1 {return fmt.Errorf("%s delivery rows: Go %d, model 1",kind,matching)}
 }
 env:=w["env"].(modelreplay.Record)
 if d.name=="check_message" {
  got:=podResumes(t,r.pool,d.worker.Issue)
  if (got>0)!=(env["resume"]==true) {return fmt.Errorf("production-check message wake: Go resumes %d, model resume=%v",got,env["resume"])}
  check:=readProductionCheck(t,r.pool,r.records,d.worker.Issue)
  if check.Looks!=1 || check.LookOpen {return fmt.Errorf("message moved the look schedule: %+v",check)}
 }
 if strings.HasPrefix(d.name,"role") || d.name=="hook_line" || d.name=="gate" {
  machine,_:=r.sup.Machine(d.worker.Token)
  got:=machine.Claim()
  if (env["claim"]=="released")!=got.Released() {return fmt.Errorf("claim release state: Go %s/%s, model %v",got.State,got.SuspendedBy,env["claim"])}
 }
 return nil
}

func deliveryReplayVar(t *testing.T,s modelreplay.State,name string)modelreplay.Value {
 t.Helper()
 for key,value:=range s.Vars {if key==name || strings.HasSuffix(key,"::"+name) {return value}}
 t.Fatalf("state has no %s: %+v",name,s.Vars);return nil
}
func deliveryReplayRecord(t *testing.T,value modelreplay.Value)modelreplay.Record {
 t.Helper();r,ok:=value.(modelreplay.Record);if !ok {t.Fatalf("not a model record: %T",value)};return r
}
func deliveryReplayInt(value modelreplay.Value)int64 {return value.(*big.Int).Int64()}
