package daemon

//ci:reads tests/models/role-delivery Shared-path replays use the same protocol and input modules.

import (
 "bytes"
 "context"
 "crypto/sha256"
 "encoding/json"
 "errors"
 "fmt"
 "net/http"
 "net/http/httptest"
 "strings"
 "testing"
 "time"

 "github.com/jackc/pgx/v5"
 "github.com/sjawhar/envoy/modelreplay"
 "github.com/sjawhar/legion/daemon/internal/admit"
 "github.com/sjawhar/legion/daemon/internal/api"
 "github.com/sjawhar/legion/daemon/internal/claim"
 "github.com/sjawhar/legion/daemon/internal/dispatch"
 "github.com/sjawhar/legion/daemon/internal/intake"
 "github.com/sjawhar/legion/daemon/internal/notify"
 "github.com/sjawhar/legion/daemon/internal/phase"
 "github.com/sjawhar/legion/daemon/internal/record"
 "github.com/sjawhar/legion/daemon/internal/runtime/fake"
 "github.com/sjawhar/legion/daemon/internal/store"
 "github.com/sjawhar/legion/daemon/internal/supervise"
 "github.com/sjawhar/legion/daemon/internal/workflow"
)

func deliveryTrace(t *testing.T, module string, steps int, apply func(modelreplay.Record) error, compare func(modelreplay.Record, modelreplay.Record) error) {
 t.Helper()
 for _, trace := range modelreplay.Quint(t).Run(t,modelreplay.RunOptions{
  Main:"tests/models/role-delivery/replay.qnt", Module:module, Seed:"0x626602", Traces:1, Samples:1, Steps:steps,
 }) {
  if len(trace.States)!=steps+1 {t.Fatalf("replay input did not run to its end: %d states, want %d",len(trace.States),steps+1)}
  modelreplay.Replay(t,trace,func(s modelreplay.State)error{
   w:=deliveryReplayRecord(t,deliveryReplayVar(t,s,"w"))
   e:=deliveryReplayRecord(t,deliveryReplayVar(t,s,"last"))
   if s.Index!=0 {if err:=apply(e);err!=nil{return err}}
   return compare(w,e)
  })
 }
}

func deliverySharedPaths(t *testing.T) {
 for _,tc:=range []struct{name string;steps int}{
  {"gate_open",4},{"gate_open_active",3},{"gate_latest",3},{"gate_new_approval",4},{"gate_generation",4},{"gate_two_steps",6},{"gate_other_approval",6},
 } {t.Run(tc.name,func(t *testing.T){
  d:=newDeliveryGateReplay(t)
  deliveryTrace(t,"replay_"+tc.name,tc.steps,d.apply,d.compare)
 })}
 for _,tc:=range []struct{name string;steps int}{
  {"held_callback",5},{"held_callback_retry",8},{"held_unnamed",5},{"held_elsewhere",7},{"held_noholder",7},{"held_sent_launch",6},
 } {t.Run(tc.name,func(t *testing.T){
  d:=newDeliveryHeldReplay(t,tc.name)
  deliveryTrace(t,"replay_"+tc.name,tc.steps,d.apply,d.compare)
 })}
 for _,tc:=range []struct{name string;steps int}{
  {"pause_ready",11},{"pause_second",7},{"pause_release_before",5},{"pause_release_after",9},{"pause_takeover",6},
 } {t.Run(tc.name,func(t *testing.T){
  d:=newDeliveryPauseReplay(t)
  deliveryTrace(t,"replay_"+tc.name,tc.steps,d.apply,d.compare)
 })}
 t.Run("existing_architect_notice_publication",deliveryExistingNoticePublication)
 t.Run("existing_activity_report",deliveryExistingActivityReport)
 t.Run("existing_delivery_wake_repair",deliveryExistingWakeRepair)
}

// This driver records real gate facts and the holder's real told row. The mapping contains
// only generated outbox IDs. It does not manufacture the Gate metadata absent at 5dd96109.
type deliveryGateReplay struct {
 t *testing.T
 rig *newsPathRig
 token claim.Token
 machine *supervise.Machine
 ids map[int]int64
 listener *controllerRoleListener
}

func newDeliveryGateReplay(t *testing.T)*deliveryGateReplay {
 r:=newNewsPathRig(t,1,pathMember{key:pathRoot,at:phase.Testing})
 r.told(pathRoot,record.AudienceHolder,1)
 r.told(pathRoot,record.AudienceArchitect,1)
 steps:=[]record.DesignStep{record.DesignStepCriteria,record.DesignStepSpec}
 r.engine=workflow.New(r.records,workflow.Config{Project:"LEGION",Repositories:testRepositories,Steps:steps},quietLogger())
 r.admission=admit.New(r.records,r.engine,1,"LEGION",quietLogger())
 r.runner.gatedSteps=steps
 r.runner.handlers=[]intake.Handler{r.engine,r.admission}
 r.inTx(func(tx pgx.Tx)error{
  approved:=1
  if err:=r.records.PutGate(r.ctx,tx,record.DesignGate{Issue:pathRoot,Step:record.DesignStepCriteria,ArtifactID:"model-delivery-criteria",
   LatestVersion:1,ApprovedVersion:&approved,ApprovedMark:record.EventMark{Seq:10},EverOpened:true});err!=nil{return err}
  for _,audience:=range []record.DesignAudience{record.AudienceHolder,record.AudienceArchitect} {
   if err:=r.records.RaiseTold(r.ctx,tx,pathRoot,audience,raisedTo(map[record.DesignStep]int{record.DesignStepCriteria:1,record.DesignStepSpec:1}),time.Now());err!=nil{return err}
  }
  return nil
 })
 token:=mustClaimToken(t,pathRoot,claim.RoleTester)
 c:=liveClaim(1,token,r.sup.deps.PluginContract)
 c.Token,c.Project,c.Tree,c.Issue,c.Role,c.State=token,"legion",pathRoot,pathRoot,claim.RoleTester,supervise.StateIdle
 m,_,err:=r.sup.Create(t.Context(),c,"");if err!=nil {t.Fatal(err)}
 l:=newControllerRoleListener();l.answer(c.Session,notify.StateLive)
 server:=httptest.NewServer(l);t.Cleanup(server.Close)
 r.runner.notices=notify.New(server.URL,"")
 return &deliveryGateReplay{t:t,rig:r,token:token,machine:m,ids:make(map[int]int64),listener:l}
}

func (d *deliveryGateReplay) apply(e modelreplay.Record)error {
 r,t:=d.rig,d.t
 switch e["name"] {
 case "release":return d.machine.Handle(t.Context(),supervise.RequestSuspend{Claim:d.token,By:supervise.SuspendedByReleased,Reason:"model release"})
 case "close","open","close-other","open-other":
  kind:=intake.DispatchArtifactChangesRequested
  if e["name"]=="open" || e["name"]=="open-other" {kind=intake.DispatchArtifactApproved}
  if e["name"]=="close-other" || e["name"]=="open-other" {
   r.marks++
   _,err:=intake.ApplyFact(t.Context(),r.pool,"dispatch",fmt.Sprintf("criteria-%d",r.marks),intake.DispatchArtifact{
    Key:pathRoot,ArtifactID:"model-delivery-criteria",Kind:kind,Version:1,Mark:record.EventMark{Seq:r.marks},
    Actor:dispatch.Actor{Kind:"user",ID:"alice"}},r.engine,r.admission)
   if err!=nil{return err}
  } else {r.dispatchEvent(kind,1)}
  for _,row:=range r.held(ofKind(record.OutboxKindRoleMessage)) {
   payload:=row.payload.(record.RoleMessage)
   if payload.Role==string(d.token) {
    known:=false;for _,id:=range d.ids {if id==row.id {known=true}}
    if !known {d.ids[len(d.ids)]=row.id}
   }
  }
 case "approve":r.dispatchEvent(intake.DispatchArtifactApproved,2)
 case "approve-other":
  r.marks++
  _,err:=intake.ApplyFact(t.Context(),r.pool,"dispatch",fmt.Sprintf("criteria-approve-%d",r.marks),intake.DispatchArtifact{
   Key:pathRoot,ArtifactID:"model-delivery-criteria",Kind:intake.DispatchArtifactApproved,Version:2,
   Mark:record.EventMark{Seq:r.marks},Actor:dispatch.Actor{Kind:"user",ID:"alice"}},r.engine,r.admission)
  return err
 case "leave-workflow":
  _,err:=intake.ApplyFact(t.Context(),r.pool,"dispatch","delivery-gate-leave",intake.DispatchIssue{Key:pathRoot,
   Seq:100,Type:"issue.updated",Status:"backlog",HandedOver:true,ResolvedRepo:"acme/widgets",Title:pathRoot,Rank:"U"},r.engine,r.admission)
  return err
 case "rerun":
  // Existing close tests use this store fixture for the record of a re-admitted run.
  // Preserve testing here so this case isolates generation, not the old holder's phase.
  reopenTheIssue(t,r.pool,r.records,pathRoot)
  return store.Transact(t.Context(),r.pool,func(ctx context.Context,tx pgx.Tx)error{
   issue,err:=r.records.Issue(ctx,tx,pathRoot);if err!=nil{return err}
   issue.Phase=phase.Testing
   return r.records.PutIssue(ctx,tx,*issue)
  })
 case "run":
  id,ok:=d.ids[int(deliveryReplayInt(e["row"]))];if !ok {return fmt.Errorf("gate writer made no holder row for %v",e)}
  r.run(func(row pathRow)bool{return row.id==id})
 default:return fmt.Errorf("gate replay has no input %v",e)
 }
 return nil
}

func (d *deliveryGateReplay) compare(w,e modelreplay.Record)error {
 r,t:=d.rig,d.t
 env:=w["env"].(modelreplay.Record)
 var issue *record.Issue
 var gates map[record.DesignStep]record.DesignGate
 if err:=store.Transact(t.Context(),r.pool,func(ctx context.Context,tx pgx.Tx)error{
  var err error
  issue,err=r.records.Issue(ctx,tx,pathRoot);if err!=nil{return err}
  gates,err=r.records.GatesOf(ctx,tx,pathRoot);return err
 });err!=nil{return err}
 if issue.Generation!=uint64(deliveryReplayInt(env["generation"])) {return fmt.Errorf("gate issue generation: Go %d, model %v",issue.Generation,env["generation"])}
 gate:=gates[record.DesignStepSpec]
 if record.GateOpen(gate)==(env["gate"]==true) {return fmt.Errorf("gate standing: Go %+v, model closed=%v",gate,env["gate"])}
 if gate.LatestVersion!=int(deliveryReplayInt(env["gateVersion"])) {return fmt.Errorf("gate current version: Go %d, model %v",gate.LatestVersion,env["gateVersion"])}
 other:=gates[record.DesignStepCriteria]
 if record.GateOpen(other)==(env["otherGate"]==true) || other.LatestVersion!=int(deliveryReplayInt(env["otherVersion"])) {return fmt.Errorf("other gate standing/version: Go %+v, model %+v",other,env)}
 told:=r.toldOf(pathRoot,record.AudienceHolder)
 // The opening counter is shared by the stored told row and these close/open inputs.
 // An approval that changes no standing gate queues design news but no gate move.
 if told.Opening!=int(deliveryReplayInt(env["gateSeq"])+deliveryReplayInt(env["otherSeq"])) || told.OpeningOwed {return fmt.Errorf("gate holder opening: Go %+v, model moves %v/%v, not owed news",told,env["gateSeq"],env["otherSeq"])}
 if took,known:=told.Took(record.DesignStepSpec);!known || took!=1 {return fmt.Errorf("gate holder baseline changed without delivery: %+v",told)}
 wantPublishes:=0
 for i,value:=range w["rows"].(modelreplay.List) {
  row:=value.(modelreplay.Record);if row["kind"]!="gate" {continue}
  id,ok:=d.ids[i];if !ok {return fmt.Errorf("gate writer made no row %d",i)}
  var count,attempts int
  if err:=r.pool.QueryRow(t.Context(),"select count(*),coalesce(max(attempts),0) from outbox where id=$1",id).Scan(&count,&attempts);err!=nil{return err}
  live:=0;if row["live"]==true {live=1}
  if count!=live || (count!=0 && attempts!=int(deliveryReplayInt(row["attempts"]))) {return fmt.Errorf("gate row %d: Go count=%d attempts=%d; model live=%v attempts=%v",i,count,attempts,row["live"],row["attempts"])}
  if row["end"]=="published" {wantPublishes++}
 }
 got:=d.listener.publishes()
 if len(got)!=wantPublishes {return fmt.Errorf("gate publications: Go %+v, model %d after %v",got,wantPublishes,e)}
 for _,p:=range got {
  if p.Topic!=notify.RoleTopicPrefix+string(d.token) || (p.Keep!=nil && *p.Keep) {return fmt.Errorf("gate publication addressed or kept incorrectly: %+v",p)}
  matched:=false
  for i,id:=range d.ids {
   if p.DedupeKey!=record.OutboxKey(id) {continue}
   row:=w["rows"].(modelreplay.List)[i].(modelreplay.Record)
   state:="closed";if row["open"]==true {state="opened"}
   step:="spec";if deliveryReplayInt(row["gateStep"])==1 {step="criteria"}
   if row["end"]!="published" || !strings.HasPrefix(p.Message,"The design gate of "+pathRoot+" "+state) ||
    !strings.Contains(p.Message,fmt.Sprintf("version %d",deliveryReplayInt(row["version"]))) ||
    !strings.Contains(p.Message,step+" document") {return fmt.Errorf("gate publication differs from row %d: %+v, model %+v",i,p,row)}
   matched=true
  }
  if !matched {return fmt.Errorf("gate publication has no model row identity: %+v",p)}
 }
 return nil
}

// A refused callback is an injected store failure, not an adapter-owned outcome.
// The production endMergeForwardAsk transaction and its rollback still do all the work.
type deliveryEndFailure struct {record.Store; refuse bool}
func (s *deliveryEndFailure) FinishLeasedOutbox(ctx context.Context,tx pgx.Tx,id int64,lease string)error {
 if s.refuse {return errors.New("model replay: the store refuses the ask's end")}
 return s.Store.FinishLeasedOutbox(ctx,tx,id,lease)
}

type deliveryHeldReplay struct {
 t *testing.T
 name string
 runner *outbox
 pool *store.Pool
 machine *supervise.Machine
 publisher *holderPublisher
 records *deliveryEndFailure
 id int64
}

func newDeliveryHeldReplay(t *testing.T,name string)*deliveryHeldReplay {
 p:=&holderPublisher{}
 asked:=implementersAsk()
 runner,sup,pool,_:=mergeForwardRunner(t,p,&asked)
 token:=mustClaimToken(t,"LEGION-208",claim.RoleImplementer)
 m,_,err:=sup.Create(t.Context(),supervise.Claim{Token:token,Project:"legion",Tree:"LEGION-208",Issue:"LEGION-208",
  Role:claim.RoleImplementer,State:supervise.StateQueued,Session:"ses-implementer",SessionFile:t.TempDir()+"/session.jsonl"},"")
 if err!=nil {t.Fatal(err)}
 sup.deps.Conns.(*fake.Conns).Register(token,fake.NewConn())
 p.holdBy(func()string{return m.Claim().Session})
 fault:=&deliveryEndFailure{Store:runner.records};runner.records=fault
 return &deliveryHeldReplay{t:t,name:name,runner:runner,pool:pool,machine:m,publisher:p,records:fault}
}

func (d *deliveryHeldReplay) apply(e modelreplay.Record)error {
 t:=d.t
 switch e["name"] {
 case "as-forward","sent-at-next-launch":
  // These inputs choose the wrapper and its payload's sent-launch fence; write applies them.
 case "write":
  ask:=owedAsk
  if d.name=="held_sent_launch" {ask.SentLaunch=2}
  row:=mustOutboxRow(t,"LEGION-208",ask,time.Now().Add(-time.Minute))
  enqueueOutbox(t,d.pool,d.runner.records,row)
  if err:=d.pool.QueryRow(t.Context(),"select id from outbox where issue='LEGION-208' and kind='merge_forward' order by id desc limit 1").Scan(&d.id);err!=nil{return err}
 case "first-launch":
  if err:=d.machine.Handle(t.Context(),supervise.RequestSpawn{Claim:d.machine.Claim().Token});err!=nil{return err}
  d.machine.Wait()
 case "register":
  c:=d.machine.Claim()
  if err:=d.machine.Handle(t.Context(),supervise.StreamHello{Claim:c.Token,Generation:c.Generation});err!=nil{return err}
  if err:=d.machine.Handle(t.Context(),supervise.RequestRegister{Claim:c.Token,Generation:c.Generation,
   Session:"ses-implementer",SessionFile:t.TempDir()+"/session.jsonl"});err!=nil{return err}
  d.machine.Wait()
 case "ready":
  c:=d.machine.Claim()
  return d.machine.Handle(t.Context(),supervise.RequestReady{Claim:c.Token,Generation:c.Generation,Session:c.Session})
 case "callback-fails":d.records.refuse=true
 case "callback-ok":d.records.refuse=false
 case "run":
  switch e["answer"] {
  case "unnamed":d.publisher.holdBy(func()string{return ""})
  case "elsewhere":d.publisher.holdBy(func()string{return "ses-of-an-earlier-holder"})
  case "noholder":d.publisher.setAbsent(notify.RoleTopicPrefix+string(d.machine.Claim().Token))
  case "ok":d.publisher.setAbsent();d.publisher.holdBy(func()string{return d.machine.Claim().Session})
  }
  var next time.Time
  if err:=d.pool.QueryRow(t.Context(),"select next_at from outbox where id=$1",d.id).Scan(&next);err!=nil{return err}
  d.runner.now=func()time.Time{return next.Add(time.Microsecond)}
  return d.runner.runRow(t.Context(),record.OutboxRow{ID:d.id,Kind:record.OutboxKindMergeForward,Issue:"LEGION-208"})
 default:return fmt.Errorf("held replay has no input %v",e)
 }
 return nil
}

func (d *deliveryHeldReplay) compare(w,e modelreplay.Record)error {
 model:=w["rows"].(modelreplay.List)[0].(modelreplay.Record)
 if model["kind"]=="" {return nil}
 var count,attempts int
 if err:=d.pool.QueryRow(d.t.Context(),"select count(*),coalesce(max(attempts),0) from outbox where id=$1",d.id).Scan(&count,&attempts);err!=nil{return err}
 want:=0;if model["live"]==true {want=1}
 if count!=want || (count!=0 && attempts!=int(deliveryReplayInt(model["attempts"]))) {return fmt.Errorf("held row: Go count=%d attempts=%d; model live=%v attempts=%v after %v",count,attempts,model["live"],model["attempts"],e)}
 calls,published:=d.publisher.snapshot()
 if calls!=int(deliveryReplayInt(model["calls"])) {return fmt.Errorf("held publish calls: Go %d, model %v",calls,model["calls"])}
 // This rig records attempts, not a stream. Check dedupe identities accepted for the current
 // session (or unnamed), not copies stored for another holder; those still count as calls.
 keys:=map[string]bool{}
 for _,p:=range published {
  if p.key!=record.OutboxKey(d.id) || p.keep {return fmt.Errorf("held publication: %+v",p)}
  if p.holder!="" && p.holder!=d.machine.Claim().Session {continue}
  keys[p.key]=true
 }
 if len(keys)!=int(deliveryReplayInt(model["stored"])) {return fmt.Errorf("held publication identities: Go %v, model %v",keys,model["stored"])}
 sent:=recordedSentLaunch(d.t,d.pool)
 if sent!=uint64(deliveryReplayInt(model["toldLaunch"])) {return fmt.Errorf("callback's stored sent launch: Go %d, model %v",sent,model["toldLaunch"])}
 if model["end"]=="published" {
  var queued int
  var nextLaunch uint64
  if err:=d.pool.QueryRow(d.t.Context(),"select count(*),coalesce(max((payload->>'sentLaunch')::bigint),0) from outbox where issue='LEGION-208' and kind='merge_forward' and id<>$1",d.id).Scan(&queued,&nextLaunch);err!=nil{return err}
  wantQueued:=0
  if sent==0 {wantQueued=1}
  if queued!=wantQueued || (queued==1 && nextLaunch!=d.machine.Claim().Generation) {return fmt.Errorf("callback's real requeue: rows=%d next launch=%d, want %d rows for launch %d",queued,nextLaunch,wantQueued,d.machine.Claim().Generation)}
 }
 return nil
}

type deliveryPauseReplay struct {
 t *testing.T
 rig *pauseRig
 runner *outbox
 machine *supervise.Machine
 listener *controllerRoleListener
 row int64
 pauseID int64
}

func newDeliveryPauseReplay(t *testing.T)*deliveryPauseReplay {
 r:=newPauseRig(t)
 sup,_:=r.supervisor()
 sup.deps.Store=r.st
 sup.deps.PauseStopped=r.pauses.stopped
 r.pauses.supervisor=sup
 token:=mustClaimToken(t,pauseIssue,claim.RoleImplementer)
 c:=liveClaim(1,token,sup.deps.PluginContract)
 c.Token,c.Project,c.Tree,c.Issue,c.Role,c.State=token,"legion",pauseIssue,pauseIssue,claim.RoleImplementer,supervise.StateIdle
 m,_,err:=sup.Create(t.Context(),c,"");if err!=nil {t.Fatal(err)}
 sup.deps.Conns.(*fake.Conns).Register(token,fake.NewConn())
 l:=newControllerRoleListener();l.answer("","gone")
 server:=httptest.NewServer(l);t.Cleanup(server.Close)
 runner:=&outbox{pool:r.pool,records:r.pauses.records,trees:r.st,supervisor:sup,project:"legion",dispatchProject:"LEGION",
  notices:notify.New(server.URL,""),now:time.Now,log:quietLogger()}
 return &deliveryPauseReplay{t:t,rig:r,runner:runner,machine:m,listener:l}
}

func (d *deliveryPauseReplay) apply(e modelreplay.Record)error {
 t,r:=d.t,d.rig
 c:=d.machine.Claim()
 switch e["name"] {
 case "pause-on":d.pauseID=r.pauseLegion().ID
 case "pause-stop":return d.machine.Handle(t.Context(),supervise.RequestSuspend{Claim:c.Token,By:supervise.SuspendedByReleased,Reason:"model pause stop",Pause:d.pauseID})
 case "pause-off":r.resume()
 case "write":
  enqueueOutbox(t,r.pool,d.runner.records,mustOutboxRow(t,pauseIssue,record.RoleMessage{Role:string(c.Token),Body:"The checks of your head settled."},time.Now()))
  return r.pool.QueryRow(t.Context(),"select id from outbox where issue=$1 and kind='role_message' order by id desc limit 1",pauseIssue).Scan(&d.row)
 case "resume":
  if err:=d.machine.Handle(t.Context(),supervise.RequestResume{Claim:c.Token,By:supervise.SuspendedByOperator});err!=nil{return err}
  d.machine.Wait()
 case "register":return launchComesUp(d.machine,false)
 case "ready":return d.machine.Handle(t.Context(),supervise.RequestReady{Claim:c.Token,Generation:c.Generation,Session:c.Session})
 case "turn":return d.machine.Handle(t.Context(),supervise.StreamTurnStart{Claim:c.Token})
 case "release":
  if err:=d.machine.Handle(t.Context(),supervise.RequestSuspend{Claim:c.Token,By:supervise.SuspendedByReleased,Reason:"model idle release"});err!=nil{return err}
  _,_,err:=r.st.RecordPodRelease(t.Context(),store.PodRelease{Project:"legion",Issue:pauseIssue,Generation:1,Roles:[]string{"implementer"},At:time.Now()})
  return err
 case "takeover":return d.machine.Handle(t.Context(),supervise.RequestSuspend{Claim:c.Token,By:supervise.SuspendedByOperator,Reason:"model takeover"})
 case "run":
  if e["answer"]=="ok" {d.listener.answer(c.Session,notify.StateLive)} else {d.listener.answer("","gone")}
  var next time.Time
  if err:=r.pool.QueryRow(t.Context(),"select next_at from outbox where id=$1",d.row).Scan(&next);err!=nil{return err}
  d.runner.now=func()time.Time{return next.Add(time.Microsecond)}
  return d.runner.runRow(t.Context(),record.OutboxRow{ID:d.row,Kind:record.OutboxKindRoleMessage,Issue:pauseIssue})
 default:return fmt.Errorf("pause replay has no input %v",e)
 }
 return nil
}

func (d *deliveryPauseReplay) compare(w,e modelreplay.Record)error {
 model:=w["rows"].(modelreplay.List)[0].(modelreplay.Record)
 if model["kind"]=="" {return nil}
 var count,attempts int
 var mark int64
 if err:=d.rig.pool.QueryRow(d.t.Context(),"select count(*),coalesce(max(attempts),0),coalesce(max(held_by_pause),0) from outbox where id=$1",d.row).Scan(&count,&attempts,&mark);err!=nil{return err}
 want:=0;if model["live"]==true {want=1}
 if count!=want || (count!=0 && attempts!=int(deliveryReplayInt(model["attempts"]))) {return fmt.Errorf("pause row: Go count=%d attempts=%d; model live=%v attempts=%v after %v",count,attempts,model["live"],model["attempts"],e)}
 if count!=0 && (mark!=0)!=(model["pauseMark"]==true) {return fmt.Errorf("held row pause mark: Go %d, model %v",mark,model["pauseMark"])}
 env:=w["env"].(modelreplay.Record)
 stopped,err:=d.rig.st.StoppedByAPause(d.t.Context(),"legion",pauseIssue,d.machine.Claim().Token);if err!=nil{return err}
 // A takeover changes owing, not the historical stop. A later pod release does clear it.
 if (e["name"]=="release" || e["name"]=="pause-stop") && (stopped!=0)!=(env["pauseStopped"]==true) {return fmt.Errorf("stored pause-stop debt: Go pause %d, model stopped=%v",stopped,env["pauseStopped"])}
 wantPublished:=0;if model["end"]=="published" {wantPublished=1}
 if got:=d.listener.publishes();len(got)!=wantPublished {return fmt.Errorf("pause row publishes: Go %+v, model %d",got,wantPublished)}
 return nil
}

// Commit the real store take without the in-process resume, as a crash between those two
// operations leaves it. The hook's next attempt must repair that same open wake.
func deliveryExistingWakeRepair(t *testing.T) {
 r:=newPriorityWakeRig(t)
 c:=r.seed(supervise.StateSuspended)
 publisher:=&holderPublisher{}
 r.runner.notices=publisher
 took,err:=r.st.TakeDeliveryWake(t.Context(),"legion",c.Issue,c.Token,1,r.clock.Now(),0)
 if err!=nil || !took.Taken {t.Fatalf("create the committed take without its resume: %+v, %v",took,err)}
 id,_,found,err:=r.st.OpenPodResume(t.Context(),"legion",c.Issue,c.Role)
 if err!=nil || !found {t.Fatalf("the take left no open resume: %d %t %v",id,found,err)}
 machine,_:=r.sup.Machine(c.Token)
 if !machine.Claim().Released() {t.Fatal("the control did not leave a released claim behind the committed take")}
 enqueueOutbox(t,r.pool,r.records,mustOutboxRow(t,c.Issue,record.HookPrompt{Hook:"work-back",Role:c.Role,
  From:phase.Accepting,To:phase.Implementing,Count:1,Prompt:"Read the move back before working."},r.clock.Now()))
 if err:=r.runner.RunOnce(t.Context());err!=nil {t.Fatal(err)}
 after,_,open,err:=r.st.OpenPodResume(t.Context(),"legion",c.Issue,c.Role)
 if err!=nil || !open || after!=id || machine.Claim().Released() {t.Fatalf("committed take repair: resume %d -> %d, open=%t claim=%+v error=%v",id,after,open,machine.Claim(),err)}
 if calls,_:=publisher.snapshot();calls!=0 {t.Fatalf("the repair published %d times before the repaired launch registered",calls)}
 var count,attempts int
 if err:=r.pool.QueryRow(t.Context(),"select count(*),coalesce(max(attempts),0) from outbox where issue=$1 and kind='hook_prompt'",c.Issue).Scan(&count,&attempts);err!=nil {t.Fatal(err)}
 if count!=1 || attempts!=1 {t.Fatalf("the repairing hook has rows=%d attempts=%d, want one waiting attempt",count,attempts)}
 t.Log("The next real delivery attempt repaired the committed take and reused its existing resume.")
}

// A wait_bound writer does not exist at 5dd96109. Do not fabricate its row. This independent
// control reaches the existing architect-notice publisher with a real, supported notice while
// an older status row backs off; it does not claim that a bound notice was produced.
func deliveryExistingNoticePublication(t *testing.T) {
 d:=newDeliveryReplay(t,"status_publication_control")
 r,c:=d.real,d.worker
 token:=mustClaimToken(t,c.Issue,claim.RoleArchitect)
 architect:=liveClaim(2,token,r.sup.deps.PluginContract)
 architect.Token,architect.Project,architect.Tree,architect.Issue,architect.Role,architect.State=token,"legion",c.Tree,c.Issue,claim.RoleArchitect,supervise.StateIdle
 if _,_,err:=r.sup.Create(t.Context(),architect,"");err!=nil {t.Fatal(err)}
 d.listener.answer(architect.Session,notify.StateLive)
 enqueueOutbox(t,r.pool,r.records,mustOutboxRow(t,c.Issue,record.OrdinaryStatusWrite("in_progress","todo",""),r.clock.Now()))
 enqueueOutbox(t,r.pool,r.records,mustOutboxRow(t,c.Issue,record.Notice{Kind:"phase-finished",Role:claim.RoleTester,Phase:phase.Testing},r.clock.Now()))
 var id int64
 if err:=r.pool.QueryRow(t.Context(),"select id from outbox where issue=$1 and kind='notice'",c.Issue).Scan(&id);err!=nil {t.Fatal(err)}
 if err:=r.runner.RunOnce(t.Context());err!=nil {t.Fatal(err)}
 var statusRows,attempts,noticeRows int
 if err:=r.pool.QueryRow(t.Context(),"select count(*),coalesce(max(attempts),0) from outbox where issue=$1 and kind='dispatch_status'",c.Issue).Scan(&statusRows,&attempts);err!=nil {t.Fatal(err)}
 if err:=r.pool.QueryRow(t.Context(),"select count(*) from outbox where id=$1",id).Scan(&noticeRows);err!=nil {t.Fatal(err)}
 got:=d.listener.publishes()
 if statusRows!=1 || attempts!=1 || noticeRows!=0 || len(got)!=1 || got[0].Topic!=notify.RoleTopicPrefix+string(token) || got[0].DedupeKey!=record.OutboxKey(id) || (got[0].Keep!=nil && *got[0].Keep) {
  t.Fatalf("existing notice publication: status rows=%d attempts=%d notice rows=%d publishes=%+v",statusRows,attempts,noticeRows,got)
 }
 t.Log("Existing architect notice published while an older status row retried; no wait_bound row was synthesized.")
}

// This control uses only SessionActivity's actual baseline fields. The absent failure-start /
// error payload and notification sweep are documented as missing production operations.
func deliveryExistingActivityReport(t *testing.T) {
 r:=newPriorityWakeRig(t)
 token:=mustClaimToken(t,"LEGION-1",claim.RoleImplementer)
 c:=liveClaim(1,token,r.sup.deps.PluginContract)
 c.Token,c.Project,c.Tree,c.Issue,c.Role,c.State=token,"legion","LEGION-1","LEGION-1",claim.RoleImplementer,supervise.StateIdle
 const secret="model-replay-test-secret"
 hash:=sha256.Sum256([]byte(secret));c.CapabilityHash=hash[:]
 putOutboxIssue(t,r.pool,r.records,record.Issue{Key:c.Issue,Tree:c.Tree,Project:"LEGION",Title:c.Issue,Repo:"acme/widgets",GitHubRepo:"acme/widgets",DefaultBranch:"main",Phase:phase.Implementing,Generation:1,Status:"in_progress",Rank:"U"})
 if _,_,err:=r.sup.Create(t.Context(),c,"");err!=nil {t.Fatal(err)}
 handler:=api.NewServer("127.0.0.1",0,api.Options{Supervisor:r.sup,Project:"legion",ClaimActivity:r.st}).Handler
 at:=time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
 reminder:=at.Add(5*time.Minute)
 for _,activity:=range []claim.SessionActivity{
  {At:at,BackgroundWork:claim.BackgroundWork{Running:true,Kinds:[]string{"async-job","subagent"}},Phase:claim.PhaseActivity{NextReminderAt:&reminder}},
  {At:at.Add(time.Minute)},
 } {
  body,err:=json.Marshal(claim.ActivityRequest{ClaimToken:token,SessionID:c.Session,Secret:secret,Activity:activity});if err!=nil {t.Fatal(err)}
  req:=httptest.NewRequest(http.MethodPost,"/legion/v1/claims/activity",bytes.NewReader(body));req.Header.Set("Content-Type","application/json")
  answer:=httptest.NewRecorder();handler.ServeHTTP(answer,req)
  if answer.Code!=http.StatusNoContent || answer.Body.Len()!=0 {t.Fatalf("actual activity route: %d %s",answer.Code,answer.Body)}
  var storedAt *time.Time
  var running bool
  var kinds string
  var next *time.Time
  if err:=r.pool.QueryRow(t.Context(),"select activity_at,activity_background,activity_kinds,activity_next_reminder_at from claims where token=$1",string(token)).Scan(&storedAt,&running,&kinds,&next);err!=nil {t.Fatal(err)}
  wantKinds:=strings.Join(activity.BackgroundWork.Kinds,",")
  if storedAt==nil || !storedAt.Equal(activity.At) || running!=activity.BackgroundWork.Running || kinds!=wantKinds || (next==nil)!=(activity.Phase.NextReminderAt==nil) || (next!=nil && !next.Equal(*activity.Phase.NextReminderAt)) {
   t.Fatalf("activity storage: at=%v running=%t kinds=%q next=%v; request=%+v",storedAt,running,kinds,next,activity)
  }
 }
 t.Log("The baseline activity route stores and clears its four activity columns. It has no persistenceFailure input or failure-notice sweep.")
}
