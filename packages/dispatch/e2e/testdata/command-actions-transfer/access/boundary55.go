package api
import("testing";"net/http";"time";"context";"strings";"encoding/json";"github.com/sjawhar/envoy/going/agentwire"; "github.com/sjawhar/envoy/internal/dispatch/store")
func witness55Client(t *testing.T,w commandWitness)agentwire.Client{return workerTLSClientFor(t,w.server)}
func witness55Claim(t *testing.T,client agentwire.Client,id string)*agentwire.ClaimedRun{t.Helper();got,err:=client.Claim(t.Context(),agentwire.ClaimRequest{Instance:"observed"});if err!=nil||got.Run==nil||got.Run.ID!=id{t.Fatalf("claim: %v %v",got.Run!=nil,err)};return got.Run}
func witness55Read(t *testing.T,client agentwire.Client,run *agentwire.ClaimedRun,issue string,step int)(int,string){t.Helper();args,_:=json.Marshal(map[string]string{"issue":issue});ans,err:=client.Call(t.Context(),agentwire.CallRequest{Run:run.ID,LeaseToken:run.LeaseToken,Step:step,Call:1,Kind:agentwire.KindRoute,Tool:agentwire.ReadProgress,Arguments:args});if err!=nil||ans.Cut{t.Fatalf("issue read did not return: %d %v",ans.Status,err)};return ans.Status,string(ans.Body)}
func witness55Send(ctx context.Context,client agentwire.Client,run *agentwire.ClaimedRun,words string)error{data,_:=json.Marshal(map[string]string{"text":words});_,err:=client.Frames(ctx,agentwire.FramesRequest{Run:run.ID,LeaseToken:run.LeaseToken,Frames:[]agentwire.Frame{{Name:"text",Data:data}}});return err}
func witness55Update(t *testing.T,w commandWitness,sql string,args ...any){t.Helper();tag,err:=w.db.Pool.Exec(t.Context(),sql,args...);if err!=nil||tag.RowsAffected()!=1{t.Fatalf("fixture change %v affected=%d",err,tag.RowsAffected())}}
func witness55Check(t *testing.T,w commandWitness,id,marker string)bool{t.Helper();var saved bool;if err:=w.db.Pool.QueryRow(t.Context(),`select exists(select from going_run_events where run_id=$1 and strpos(data::text,$2)>0)`,id,marker).Scan(&saved);err!=nil{t.Fatal(err)};return saved}
func witness55Refuse(t *testing.T,w commandWitness,run *agentwire.ClaimedRun,err error,marker string){t.Helper();stored:=witness55Check(t,w,run.ID,marker);t.Logf("outcome error=%v private_frame=%t",err,stored);if stored||err==nil{t.Fatal("released evidence after boundary")} }
func TestWitness55Evidence(t *testing.T){for _,mode:=range []string{"live_takeover","takeover","replay","related","related_list","cross_worker"}{t.Run(mode,func(t *testing.T){
 ctx,cancel:=context.WithTimeout(t.Context(),16*time.Second);defer cancel();w:=newCommandWitness(t);client:=witness55Client(t,w);const title="sensitive boarding matrix";key:=createTestIssue(t,w.alice,"VAULT",title);peer:=createTestIssue(t,w.bob,"BOAT","public sailings")
 witness55Update(t,w,`update projects set visibility='private',owner=$1 where key='VAULT'`,commandWitnessAlice)
 if strings.HasPrefix(mode,"related"){witness55Update(t,w,`update issues set parent_key=$2 where key=$1`,peer,key)}
 revoke:=func(){witness55Update(t,w,`update projects set owner=$1 where key='VAULT'`,commandWitnessBob);res:=dispatchRequest(t,w.alice,"GET","/api/v2/issues/"+key,nil,"");if res.Code!=404{t.Fatalf("Alice expected 404 after withdrawal, got %d",res.Code)}}
 id:=startCommandBarRun(t,w.alice,"");run:=witness55Claim(t,client,id);readKey:=key;want:=title;if strings.HasPrefix(mode,"related"){readKey=peer;want=key};var status int;var body string
 if mode=="related_list"{ans,err:=client.Call(ctx,agentwire.CallRequest{Run:id,LeaseToken:run.LeaseToken,Step:1,Call:1,Kind:agentwire.KindRoute,Tool:agentwire.ReadProgress,Arguments:json.RawMessage(`{"project":"BOAT"}`)});if err!=nil||ans.Cut{t.Fatal("list read",err)};status,body=ans.Status,string(ans.Body)}else{status,body=witness55Read(t,client,run,readKey,1)};if status!=200||!strings.Contains(body,want){t.Fatalf("visible control absent: %d,%s",status,body)}
 if err:=witness55Send(ctx,client,run,"visible control");err!=nil||!witness55Check(t,w,id,"visible control"){t.Fatalf("live publication failed: %v",err)}
 switch mode{
 case "related","related_list":
 revoke();res:=dispatchRequest(t,w.alice,"GET","/api/v2/issues/"+peer,nil,"");if res.Code!=200||strings.Contains(res.Body.String(),key){t.Fatalf("bad parent control: %d %s",res.Code,res.Body)};witness55Refuse(t,w,run,witness55Send(ctx,client,run,"related "+key),"related "+key)
 case "takeover","live_takeover":
 if _,err:=client.Step(ctx,agentwire.StepRequest{Run:id,LeaseToken:run.LeaseToken,Step:1,Kind:agentwire.StepModel,Body:json.RawMessage(`{}`),Note:title});err!=nil{t.Fatal(err)};if mode=="takeover"{revoke()};witness55Update(t,w,`update going_runs set lease_ends_at=clock_timestamp()-interval '1 second' where id=$1`,id)
 takeover,err:=client.Claim(ctx,agentwire.ClaimRequest{Instance:"observed"});seen:=takeover.Run!=nil&&len(takeover.Run.History)==1&&takeover.Run.History[0].Note==title;t.Logf("reclaimed=%t note=%t err=%v",takeover.Run!=nil,seen,err);if mode=="live_takeover"{if !seen||err!=nil{t.Fatal("live takeover lost its note")}}else if takeover.Run!=nil||err==nil{t.Fatal("takeover disclosed withdrawn note")}
 case "replay":
 if err:=witness55Send(ctx,client,run,title);err!=nil{t.Fatal(err)};if err:=client.End(ctx,agentwire.EndRequest{Run:id,LeaseToken:run.LeaseToken,State:agentwire.StateDone});err!=nil{t.Fatal(err)}
 for _,withdrawn:=range []bool{false,true}{if withdrawn{revoke()};ans:=dispatchRequest(t,w.alice,"GET",commandBarRuns+"/"+id+"/events",nil,"");has:=strings.Contains(ans.Body.String(),title);t.Logf("withdrawn=%t events=%d title=%t refused=%t",withdrawn,ans.Code,has,strings.Contains(ans.Body.String(),"CALL_REFUSED"));if ans.Code!=200||has==withdrawn||withdrawn&&!strings.Contains(ans.Body.String(),"CALL_REFUSED"){t.Fatal("replay visibility mismatch")}}
 case "cross_worker":
 if ans:=dispatchRequest(t,w.bob,"GET","/api/v2/issues/"+key,nil,"");ans.Code!=http.StatusNotFound{t.Fatalf("Bob sees Alice fixture: %d",ans.Code)}
 bid:=startCommandBarRun(t,w.bob,"");other:=witness55Claim(t,client,bid);if err:=witness55Send(ctx,client,other,"Bob control");err!=nil{t.Fatalf("ordinary second publication: %v",err)};witness55Refuse(t,w,other,witness55Send(ctx,client,other,title),title)
 }
 })}}

func TestWitness55Token(t *testing.T){for _,mode:=range []string{"listed","scope","expired_wait","live_wait"}{t.Run(mode,func(t *testing.T){
 ctx,cancel:=context.WithTimeout(t.Context(),15*time.Second);defer cancel();w:=newCommandWitness(t);client:=witness55Client(t,w)
 listed:=createTestIssue(t,w.bob,"BERTH","allowed berth");other:=createTestIssue(t,w.bob,"PIER","unlisted pier");for _,key:=range []string{"BERTH","PIER"}{seedMember(t,w.db,w.server.deps,commandWitnessAlice,"restricted",key)}
 minted:=dispatchRequest(t,w.alice,"POST","/api/v1/me/agent-tokens",map[string]any{"name":"restricted member","projects":[]string{"BERTH"}},"");requireCommandStatus(t,"token",minted,201);token:=decodeBody[agentTokenResponse](t,minted)
 id:=s7CreatedRun(t,agentRequest(t,w.handler,"POST",commandBarRuns,goingRunInput{Words:"Check the pier"},token.Token));run:=witness55Claim(t,client,id)
 got,body:=witness55Read(t,client,run,listed,1);if got!=200||!strings.Contains(body,"allowed berth"){t.Fatalf("listed issue denied %d %s",got,body)}
 if err:=witness55Send(ctx,client,run,"allowed frame");err!=nil{t.Fatal(err)}
 switch mode{
 case "listed":
  requireCommandStatus(t,"original member",dispatchRequest(t,w.alice,"GET","/api/v2/issues/"+other,nil,""),200);requireCommandStatus(t,"original token",agentRequest(t,w.handler,"GET","/api/v2/issues/"+other,nil,token.Token),404)
  status,answer:=witness55Read(t,client,run,other,2);t.Logf("member=200 token=404 worker=%d title=%t",status,strings.Contains(answer,"unlisted pier"));if status!=404||strings.Contains(answer,"unlisted pier"){t.Fatal("unlisted token read")}
 case "scope":
  witness55Update(t,w,`update agent_tokens set scopes='{}' where id=$1`,token.ID);witness55Refuse(t,w,run,witness55Send(ctx,client,run,"after scope"),"after scope")
 case "expired_wait","live_wait":
  gate,err:=w.db.Pool.Begin(ctx);if err!=nil{t.Fatal(err)};defer gate.Rollback(t.Context());if err:=store.LockOwner(ctx,gate,store.ProjectOwner("BERTH"));err!=nil{t.Fatal(err)}
  if mode=="expired_wait"{witness55Update(t,w,`update agent_tokens set expires_at=clock_timestamp()+interval '1500 milliseconds' where id=$1`,token.ID)}
  released:=make(chan error,1);go func(){released<-witness55Send(ctx,client,run,"after wait")}();if early:=workerTLSWaitWhileLocked(t,ctx,gate,1,released);early.answered{t.Fatalf("no blocked publication: %v",early.err)}
  var before,after bool;if err:=gate.QueryRow(ctx,`select expires_at>clock_timestamp() from agent_tokens where id=$1`,token.ID).Scan(&before);err!=nil||!before{t.Fatal("already expired",err)}
  if mode=="expired_wait"{if _,err:=gate.Exec(ctx,`select pg_sleep(greatest(0,extract(epoch from expires_at-clock_timestamp()))::float8+0.05) from agent_tokens where id=$1`,token.ID);err!=nil{t.Fatal(err)}}
  if err:=gate.QueryRow(ctx,`select expires_at>clock_timestamp() from agent_tokens where id=$1`,token.ID).Scan(&after);err!=nil||after!=(mode=="live_wait"){t.Fatal("unexpected expiry state",err)};if err:=gate.Commit(ctx);err!=nil{t.Fatal(err)};err=<-released;t.Logf("publication blocked, beforeValid=%t afterValid=%t",before,after);if mode=="expired_wait"{witness55Refuse(t,w,run,err,"after wait")}else if err!=nil||!witness55Check(t,w,id,"after wait"){t.Fatal("live control missing",err)}
 }
})}}
