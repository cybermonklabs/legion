package api

import (
 "bufio"
 "context"
 "encoding/json"
 "fmt"
 "net"
 "net/http"
 "net/http/httptest"
 "os"
 "os/exec"
 "path/filepath"
 "strings"
 "sync/atomic"
 "testing"
 "time"

 "github.com/sjawhar/envoy/agentloop"
 "github.com/sjawhar/envoy/going"
 "github.com/sjawhar/envoy/going/agent"
 "github.com/sjawhar/envoy/going/agentwire"
 "github.com/sjawhar/envoy/going/goingtest"
 "github.com/sjawhar/envoy/internal/dispatch/auth"
 "github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
 "github.com/sjawhar/envoy/internal/oidc/oidctest"
)

func RunCommandRealBrowser(t *testing.T, mount func(Deps,auth.SigningKeys,string,string)(http.Handler,Background)) {
 w:=newCommandWitness(t)
 f:=seedCommandDocument(t,w)
 issue:=f.issue
 const first="The title is Harbour access plan."
 const second="The issue is about harbour access."
 s7Exec(t,w.db,`update issues set assignee=null where key=$1`,issue)
 left:=w.newChild(t,"Server backlog",issue)
 right:=w.newChild(t,"Web backlog",issue)
 var direct,splitting,suggesting atomic.Bool
 j1Decider(t,w.server,func(name string,q agentloop.Question)(agentloop.Decision,bool){
  if splitting.Load(){
   if q.Type=="choice"{
    selectKey:=map[string]string{"target:parent":issue,"project:server":commandWitnessProject,"project:web":commandWitnessProject,"parent:server":issue,"parent:web":issue,"placement:"+left:"server","placement:"+right:"web"}[name]
    var criteria map[string]string
    if json.Unmarshal(q.Criteria,&criteria)!=nil || selectKey=="" || criteria[selectKey]=="" ||len(criteria)<2{return agentloop.Decision{},false}
    probs:=map[string]float64{};for k:=range criteria{probs[k]=.01/float64(len(criteria)-1)};probs[selectKey]=.99
    return agentloop.Decision{Type:"choice",Choice:selectKey,Confidence:.99,Probabilities:probs},true
   }
   p:=.01
   if name=="kind:issue"||name=="operation:dispatch_issue"||name=="operation:dispatch_issue_update"||name=="target:"+left||name=="target:"+right||name=="complete"{p=.99}
   return agentloop.Decision{Type:"noul",Noul:&p},q.Type=="noul"
  }
  if suggesting.Load() && name=="delivery" {return agentloop.Decision{Type:"choice",Choice:"btw",Confidence:.99,Probabilities:map[string]float64{"btw":.99,"aside":.005,"steer":.005}},true}
  if q.Type=="choice" && name=="target:"+issue {return agentloop.Decision{Type:"choice", Choice:issue,Confidence:.99, Probabilities:map[string]float64{issue:.99,"no-match":.01}},true}
  if q.Type=="noul" {
   p:=.01
   if name=="scope:named"||name=="complete"||(direct.Load()||suggesting.Load())&&name=="kind:document"||direct.Load()&&name=="operation:dispatch_doc_edit"||suggesting.Load()&&name=="kind:message"||!direct.Load()&&!suggesting.Load()&&(name=="kind:issue"||name=="operation:dispatch_issue_update:assignee"){p=.99}
   return agentloop.Decision{Type:"noul", Noul:&p},true
  }
  t.Errorf("unexpected question: %s, type %s",name,q.Type);return agentloop.Decision{},false
 })
 card:=goingtest.NewModel(t,goingtest.Reply{Text:"Preview of this issue"})
 const message="Please review the proposed ferry schedule."
 const structuralAfter="Harbour access.\n\nNorth gate opens at nine.\n\nKeep the tide notice here.\n\nBring a printed tide table.\n\nBoard at pier three.\n"
 prose:=goingtest.NewModel(t,goingtest.Reply{Text:first},goingtest.Reply{Text:second},goingtest.Reply{Text:structuralAfter},goingtest.Reply{Text:commandDocumentRationale},goingtest.Reply{Text:message},goingtest.Reply{Text:commandDocumentAfter},goingtest.Reply{Text:commandDocumentRationale},goingtest.Reply{Text:commandDocumentAfter},goingtest.Reply{Text:commandDocumentRationale})
 provider:=func(model *goingtest.Model)agentloop.Model{return agentloop.Model{ID:"command-browser", Endpoint:agentloop.Endpoint{Kind:agentloop.OpenAIChat, BaseURL:model.URL, Token:func(context.Context)(string,error){return workerChatCanary,nil}}}}
 var err error
 w.server.deps.Answerer,err=going.NewAnswerer(going.AnswererConfig{Model:provider(card)})
 if err!=nil{t.Fatal(err)}
 web:=os.Getenv("COMMAND_WEB")
 srv:=httptest.NewUnstartedServer(nil)
 handler,bg:=mount(w.server.deps,testSigningKey,"http://"+srv.Listener.Addr().String(),filepath.Join(web,"web","dist"))
 srv.Config.Handler=handler
 srv.Start()
 defer srv.Close()
 t.Cleanup(bg.Wait)
 issuer:=oidctest.New(t)
 key:=issuer.PublishKey(t,workerTLSKeyID)
 file:=filepath.Join(t.TempDir(),"token")
 writeWorkerTLSToken(t,file,issuer.Mint(t,key,issuer.Claims(workerTLSSubject,workerTLSAudience)))
 cert,roots:=workerTLSCertificate()
 l,err:=net.Listen("tcp4","127.0.0.1:0")
 if err!=nil{t.Fatal(err)}
 endpoint,err:=bg.ListenWorkerTLS(l,cert,WorkerTLSConfig{Issuer:issuer.URL(),Audience:workerTLSAudience,Namespace:"dispatch",Account:"dispatch-command-worker",ChatToken:func(context.Context)(string,error){return workerChatCanary,nil}})
 if err!=nil{t.Fatal(err)}
 defer endpoint.Stop()
 client:=newWorkerTLSClient(t,l.Addr().String(),workerTLSName,file,roots)
 defer s7StartWorker(t,client,agent.Config{PlanConfidence:.9,Model:provider(prose)})()
 defer func(){
  var states string
  if err:=w.db.Pool.QueryRow(t.Context(),`select coalesce(jsonb_agg(jsonb_build_object('state',state,'reason',stop_reason,'login',author_login,'level',level,'lease',lease_owner,'id',r.id,'steps',(select count(*) from going_run_steps s where s.run_id=r.id),'frames',(select jsonb_agg(name order by sequence) from going_run_events e where e.run_id=r.id))), '[]')::text from going_runs r`).Scan(&states);err!=nil{t.Logf("run inspection failed: %v",err)}else{t.Logf("FINAL POSTGRES %s, prose inputs=%d",states,len(prose.Requests()))}
 }()
 ctx,cancel:=context.WithTimeout(t.Context(),115*time.Second);defer cancel()
 cmd:=exec.CommandContext(ctx,"node",filepath.Join(web,"command-browser.cjs")); cmd.Dir=web
 cmd.Stderr=os.Stderr
 output,err:=cmd.StdoutPipe();if err!=nil{t.Fatal(err)}
 input,err:=cmd.StdinPipe();if err!=nil{t.Fatal(err)}
 if err:=cmd.Start();err!=nil{t.Fatal(err)}
 defer input.Close()
 enc:=json.NewEncoder(input)
 gen,err:=peoplestore.NewPgSessionStore(w.db.Pool).EnsureSession(ctx,commandWitnessBob);if err!=nil{t.Fatal(err)}
 bob,err:=http.ParseSetCookie(auth.IssueSessionCookie(commandWitnessBob,gen,testSigningKey,false));if err!=nil{t.Fatal(err)}
 const structuralWords="Change the north gate opening time to nine, remove the obsolete ferry map paragraph, and add separate notices about bringing a printed tide table and boarding at pier three."
 if err:=enc.Encode(map[string]string{"url":srv.URL,"issue":issue,"artifact":f.artifact,"login":commandWitnessAlice,"cookie":w.aliceCookie.Value,"bobCookie":bob.Value,"bob":commandWitnessBob,"name":w.aliceCookie.Name,"direct":"Edit the spec directly. "+commandDocumentWords,"suggest":structuralWords+` Send the issue's agent a BTW: "`+message+`"`});err!=nil{t.Fatal(err)}
 var sequence []string
 var original,firstID string
 lines:=bufio.NewScanner(output)
 for lines.Scan(){
  var x struct{Action,ID string};if err:=json.Unmarshal(lines.Bytes(),&x);err!=nil{t.Fatalf("bad browser output %v",err)}
  sequence=append(sequence,x.Action)
  if x.Action=="direct"{direct.Store(true)}
  if x.Action=="split"{splitting.Store(true)}
  if x.Action=="suggest"{splitting.Store(false);suggesting.Store(true);s7Exec(t,w.db,`update issues set claimed_by='{"kind":"session","id":"ses_ferry"}', claimed_at=now() where key=$1`,issue)}
  if x.Action=="direct"{suggesting.Store(false);s7Exec(t,w.db,`update issues set claimed_by=null, claimed_at=null where key=$1`,issue)}
  if x.Action=="pending"{direct.Store(false)}
  if x.Action=="signout"{s7Exec(t,w.db,`update user_sessions set generation=generation+1 where login=$1`,commandWitnessAlice)}
  var seen string
  if err:=w.db.Pool.QueryRow(ctx,`select coalesce(assignee,'') from issues where key=$1`,issue).Scan(&seen);err!=nil{t.Fatal(err)}
  if x.Action=="signed" { original=seen }
  if x.Action=="applied" {if seen!=commandWitnessAlice{t.Fatalf("expected signed assignment, got %q",seen)}} else if seen!=original{t.Fatalf("%s: unapproved or not undone assignment %q",x.Action,seen)}
  if x.ID!="" {
   var state,owner,kind,conversation,plan string
   var effects,undo int
   if err:=w.db.Pool.QueryRow(ctx,`select r.state,g.login,g.kind,coalesce(r.conversation_id,r.id)::text,coalesce((select state from going_plans where run_id=r.id limit 1),''),(select count(*) from going_plan_landings where run_id=r.id and effect is not null),(select count(*) from going_plan_landings where run_id=r.id and reversal is not null) from going_runs r join going_run_grants g on g.run_id=r.id where r.id=$1`,x.ID).Scan(&state,&owner,&kind,&conversation,&plan,&effects,&undo);err!=nil{t.Fatal(err)}
   if owner!=commandWitnessAlice||kind!="sign_in"{t.Fatalf("expected real signed grant: %s %s",owner,kind)}
   t.Logf("PERSIST %s run=%s signed=%s state=%s conversation=%s plan=%s effects=%d reversals=%d assigned=%q",x.Action,x.ID,kind,state,conversation,plan,effects,undo,seen)
   switch x.Action {
   case "answer","follow":
    if state!=agentwire.StateDone || len(prose.Requests())!=map[string]int{"answer":1,"follow":2}[x.Action] || !strings.Contains(string(prose.Requests()[0].Body),"Harbour access plan"){t.Fatal("missing completed current-issue model read")}
    if x.Action=="answer" {firstID=x.ID} else if conversation!=firstID || firstID==x.ID { t.Fatal("follow-up did not continue the same conversation") }
   case "review","beforeReject","beforeEdit": if state!="waiting"||effects!=0{t.Fatal("did not park before approval")}
   case "rejected": if plan!="rejected"||effects!=0{t.Fatal("rejection did not settle without writes")}
   case "applied": if state!="done"||effects!=1{t.Fatal("missing recorded effect")}
   case "undone": if undo!=1{t.Fatal("no reversal recorded")}
   case "splitReview","splitApplied","splitUndo":
    var originalParents,moved,closed int
    if err:=w.db.Pool.QueryRow(ctx,`select (select count(*) from issues where parent_key=$1 and key in ($2,$3)),
     (select count(*) from issues ch join issues parent on parent.key=ch.parent_key where parent.parent_key=$1 and ((ch.key=$2 and parent.title='Server') or (ch.key=$3 and parent.title='Web'))),
     (select count(*) from issues where parent_key=$1 and title in ('Server','Web') and status='done')`,issue,left,right).Scan(&originalParents,&moved,&closed);err!=nil{t.Fatal(err)}
    t.Logf("SPLIT %s original=%d moved=%d closed=%d",x.Action,originalParents,moved,closed)
    if x.Action=="splitReview" && (originalParents!=2 ||effects!=0 || moved!=0) || x.Action=="splitApplied"&&(moved!=2||effects!=4||originalParents!=0) || x.Action=="splitUndo"&&(originalParents!=2||closed!=2||undo!=4){t.Fatal("split receipt mismatch")}
   case "suggestReview","suggestRevised","suggestApplied","suggestUndo":
    var messages int
    if err:=w.db.Pool.QueryRow(ctx,`select count(*) from messages where issue_key=$1 and body=$2 and target='session:ses_ferry'`,issue,message).Scan(&messages);err!=nil{t.Fatal(err)}
    t.Logf("MESSAGE %s sent=%d",x.Action,messages)
    f.requireDocument(t,"suggestion does not edit text",commandDocumentState{commandDocumentBefore,1,1})
    if messages!=0{t.Fatal("the unchecked message row was sent")}
    switch x.Action {
    case "suggestReview","suggestRevised":
     f.requireSuggestions(t,0,0)
     if state!="waiting"||plan!="waiting"||effects!=0{t.Fatal("draft revision or stale approval released an effect")}
    case "suggestApplied":
     f.requireSuggestions(t,1,1)
     var saved string
     err:=w.db.Pool.QueryRow(ctx,`select suggestion->>'replace_with' from comments where anchor->>'artifact_id'=$1 and suggestion is not null`,f.artifact).Scan(&saved)
     if effects!=1||err!=nil||!strings.Contains(saved,"Board at pier four.")||strings.Contains(saved,"Board at pier three."){t.Fatalf("missing approved revised suggestion: %q, effects=%d (%v)",saved,effects,err)}
    case "suggestUndo":
     f.requireSuggestions(t,1,0)
     if undo!=1{t.Fatal("Undo did not reject the revised suggestion")}
    }
   case "pendingRefused":if effects!=0 || plan!="waiting"{t.Fatalf("pending approval released after revocation: %s",plan)}
   case "edited": f.requireDocument(t,"committed direct edit",commandDocumentState{commandDocumentAfter,2,2})
   case "restored": f.requireDocument(t,"undone direct edit",commandDocumentState{commandDocumentBefore,3,3})
   case "secondEdit": f.requireDocument(t,"second direct edit",commandDocumentState{commandDocumentAfter,4,4})
   case "other","conflict": f.requireDocument(t,"kept later writer", commandDocumentState{strings.Replace(commandDocumentAfter,"Harbour access.","Updated harbour access.",1),5,5})
   case "revoke": s7Exec(t,w.db,`update projects set visibility='private',owner=$1 where key=$2`,commandWitnessBob,commandWitnessProject)
   case "refused": if len(prose.Requests())!=9{t.Fatalf("withdrawal sent a new model request: %d",len(prose.Requests()))}
   }
  }
  if x.Action=="beforeEdit" {f.requireDocument(t,"before direct edit",commandDocumentState{commandDocumentBefore,1,1})}
  if err:=enc.Encode(true);err!=nil{t.Fatal(err)}
 }
 if err:=lines.Err();err!=nil{t.Fatal(err)}
 if err:=cmd.Wait();err!=nil{t.Fatalf("actual browser stopped after %v: %v",sequence,err)}
 if fmt.Sprint(sequence)!="[signed answer follow beforeReject rejected review applied undone split splitReview splitApplied splitUndo suggest suggestReview suggestRevised suggestApplied suggestUndo direct beforeEdit edited restored secondEdit other conflict pending revoke pendingRefused refused signout cookieRefused]"{t.Fatalf("incomplete browser proof %v",sequence)}
}
