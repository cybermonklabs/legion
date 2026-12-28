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
 var direct atomic.Bool
 j1Decider(t,w.server,func(name string,q agentloop.Question)(agentloop.Decision,bool){
  if q.Type=="choice" && name=="target:"+issue {return agentloop.Decision{Type:"choice", Choice:issue,Confidence:.99, Probabilities:map[string]float64{issue:.99,"no-match":.01}},true}
  if q.Type=="noul" {
   p:=.01
   if name=="scope:named"||name=="complete"||direct.Load()&&(name=="kind:document"||name=="operation:dispatch_doc_edit")||!direct.Load()&&(name=="kind:issue"||name=="operation:dispatch_issue_update:assignee"){p=.99}
   return agentloop.Decision{Type:"noul", Noul:&p},true
  }
  t.Errorf("unexpected question: %s, type %s",name,q.Type);return agentloop.Decision{},false
 })
 card:=goingtest.NewModel(t,goingtest.Reply{Text:"Preview of this issue"})
 prose:=goingtest.NewModel(t,goingtest.Reply{Text:first},goingtest.Reply{Text:second},goingtest.Reply{Text:commandDocumentAfter},goingtest.Reply{Text:commandDocumentRationale},goingtest.Reply{Text:commandDocumentAfter},goingtest.Reply{Text:commandDocumentRationale})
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
 if err:=enc.Encode(map[string]string{"url":srv.URL,"issue":issue,"artifact":f.artifact,"login":commandWitnessAlice,"cookie":w.aliceCookie.Value,"bobCookie":bob.Value,"bob":commandWitnessBob,"name":w.aliceCookie.Name,"direct":"Edit the spec directly. "+commandDocumentWords});err!=nil{t.Fatal(err)}
 var sequence []string
 var original,firstID string
 lines:=bufio.NewScanner(output)
 for lines.Scan(){
  var x struct{Action,ID string};if err:=json.Unmarshal(lines.Bytes(),&x);err!=nil{t.Fatalf("bad browser output %v",err)}
  sequence=append(sequence,x.Action)
  if x.Action=="direct"{direct.Store(true)}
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
   case "edited": f.requireDocument(t,"committed direct edit",commandDocumentState{commandDocumentAfter,2,2})
   case "restored": f.requireDocument(t,"undone direct edit",commandDocumentState{commandDocumentBefore,3,3})
   case "secondEdit": f.requireDocument(t,"second direct edit",commandDocumentState{commandDocumentAfter,4,4})
   case "other","conflict": f.requireDocument(t,"kept later writer", commandDocumentState{strings.Replace(commandDocumentAfter,"Harbour access.","Updated harbour access.",1),5,5})
   case "revoke": s7Exec(t,w.db,`update projects set visibility='private',owner=$1 where key=$2`,commandWitnessBob,commandWitnessProject)
   case "refused": if len(prose.Requests())!=6{t.Fatalf("withdrawal sent a new model request: %d",len(prose.Requests()))}
   }
  }
  if x.Action=="beforeEdit" {f.requireDocument(t,"before direct edit",commandDocumentState{commandDocumentBefore,1,1})}
  if err:=enc.Encode(true);err!=nil{t.Fatal(err)}
 }
 if err:=lines.Err();err!=nil{t.Fatal(err)}
 if err:=cmd.Wait();err!=nil{t.Fatalf("actual browser stopped after %v: %v",sequence,err)}
 if fmt.Sprint(sequence)!="[signed answer follow beforeReject rejected review applied undone direct beforeEdit edited restored secondEdit other conflict revoke refused]"{t.Fatalf("incomplete browser proof %v",sequence)}
}
