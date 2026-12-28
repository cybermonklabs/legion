package api

import (
 "context"
 "crypto/tls"
 "encoding/binary"
 "encoding/json"
 "net"
 "strconv"
 "testing"
 "time"

 "github.com/sjawhar/envoy/going/agentwire"
)

func TestWorkerSourceBudgetAtRelease(t *testing.T) {
 w:=newCommandWitness(t);ctx:=t.Context();key:=createTestIssue(t,w.alice,"DOCK","Inspect schedule");run:=startCommandBarRun(t,w.alice,"");client:=workerTLSClientFor(t,w.server);lease:=s7Claim(t,client,run,"source-budget")
 s7Exec(t,w.db,`insert into issues (key, project_key, number, title, created_by, rank)
 select 'DOCK-' || i, 'DOCK', i, 'Barge sailing', '{"kind":"user","id":"alice"}', 'R' || i from generate_series(100,226) i`)
 paths:=make([]string,127);for i:=range paths{paths[i]="/api/v2/issues/DOCK-"+strconv.Itoa(i+100)}
 if err:=recordGoingSources(ctx,w.db.Pool,run,"dispatch_read",paths,nil);err!=nil{t.Fatal(err)}
 read:=func(i int,argument string)(agentwire.CallAnswer,error){return client.Call(ctx,agentwire.CallRequest{Run:run,LeaseToken:lease.LeaseToken,Step:i,Call:1,Kind:agentwire.KindRoute,Tool:agentwire.ReadProgress,Arguments:json.RawMessage(argument)})}
 for i:=1;i<=2;i++{ans,err:=read(i,`{"issue":"`+key+`"}`);if err!=nil||ans.Status!=200||ans.Cut{t.Fatalf("at-limit issue read %d: %d %v",i,ans.Status,err)}}
 ans,err:=read(3,`{"project":"DOCK"}`);var stored,arguments int
 if err:=w.db.Pool.QueryRow(ctx,`select count(*),count(arguments) from going_run_sources where run_id=$1`,run).Scan(&stored,&arguments);err!=nil{t.Fatal(err)}
 t.Logf("budget release=%d bytes=%d recorded=%d arguments=%d err=%v",ans.Status,len(ans.Body),stored,arguments,err)
 if err==nil||len(ans.Body)!=0||stored!=128||arguments!=0{t.Fatal("released excess read or retained unnecessary arguments")}
}

func TestWorkerBoundBeforeAuthentication(t *testing.T){
 w:=newCommandWitness(t);listener,roots,_,_,_:=newWorkerTLSFixture(t,w.server,nil);ctx,cancel:=context.WithTimeout(t.Context(),6*time.Second);defer cancel()
 dial:=func()(net.Conn,error){d:=tls.Dialer{Config:&tls.Config{ServerName:workerTLSName,RootCAs:roots,MinVersion:tls.VersionTLS13}};return d.DialContext(ctx,"tcp",listener.Addr().String())}
 for i:=0;i<16;i++{conn,err:=dial();if err!=nil{t.Fatalf("handshake %d: %v",i,err)};defer conn.Close();var header [4]byte;binary.BigEndian.PutUint32(header[:],uint32(agentwire.MaxRequestLimit));if _,err:=conn.Write(header[:]);err!=nil{t.Fatal(err)}}
 excess,err:=dial();if err==nil{excess.Close();t.Fatal("accepted a seventeenth unauthenticated maximum frame")};if ctx.Err()!=nil{t.Fatal("admission stalled",err)};t.Logf("16 incomplete frames held, excess refused: %v",err)
}
