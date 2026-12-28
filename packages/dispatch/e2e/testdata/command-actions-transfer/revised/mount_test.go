package api_test

import (
 "testing"
 "net/http"
 "github.com/sjawhar/envoy/internal/dispatch/api"
 "github.com/sjawhar/envoy/internal/dispatch/auth"
 "github.com/sjawhar/envoy/internal/dispatch/routes"
 "github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
 "github.com/sjawhar/envoy/internal/dispatch/goingrun"
 "github.com/sjawhar/envoy/internal/pglisten"
)

func TestCommandRealBrowser(t *testing.T) {
 api.RunCommandRealBrowser(t,func(deps api.Deps,keys auth.SigningKeys,base,web string)(http.Handler,api.Background){
  notices:=&pglisten.Hub{Owner:"command-browser",Dial:deps.Store.Pool.Listener}
  signals:=api.NewGoingRunEventSignal()
  notices.Handle(goingrun.EventsChannel,signals.Notify)
  notices.Handle(goingrun.RunsChannel,signals.NotifyRunChanged)
  notices.OnConnected(signals.Wake)
  ready:=make(chan struct{},1)
  notices.OnConnected(func(){select{case ready<-struct{}{}:default:}})
  app,err:=routes.BuildAppContext(routes.AppContextOptions{SigningKey:keys, ServerURL:base, WebDistDir:web, Store:deps.Store,
   Notices:notices,GoingRunEvents:signals,
   Identity:deps.Identity, People:peoplestore.NewPgPeopleStore(deps.Store.Pool,keys,nil),Sessions:peoplestore.NewPgSessionStore(deps.Store.Pool),
   InsecureCookie:true,Docs:deps.Docs,Events:deps.Events,Lifetime:t.Context(),Decider:deps.Decider,Answerer:deps.Answerer,AnswerModel:"command-browser"})
  if err!=nil{t.Fatal(err)}
  handler,bg:=routes.New(app)
  go notices.Run(t.Context())
  select{case <-ready:case <-t.Context().Done():t.Fatal("missing PostgreSQL listener")}
  return handler,bg
 })
}
