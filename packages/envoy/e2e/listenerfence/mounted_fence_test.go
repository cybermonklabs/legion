package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/listenerwire"
)

type fenceFixture struct {
	Target, Survivor fixture
	Transport, Case string
	RestartBeforeFence bool
	ControlURL, ControlTokenFile string
	PublisherHTTPTokenFile string
	DispatchURL, DispatchTokenFile, DispatchDatabaseURLFile string
	Kubeconfig, Context, Namespace, FencerPod, FencerContainer, FencerBroker, FencerToken string
}

type proxyEvent struct {
	Op, Attempt, Publisher, Action, Disposition string
	Status int
	Write oauthwire.DeliveryWriteKey
}

type mountedRecipient struct {
	actor actor
	registration oauthwire.DeliveryRegistration
	read func() (string, string)
	reply func(string,string)
}

func mountedRecipientFor(t *testing.T, f fixture, credential credential, transport string) mountedRecipient {
	t.Helper()
	a := load(credential)
	r := a.prepare(f)
	result := mountedRecipient{actor:a,registration:r}
	if transport == "nats" {
		conn := must(a.direct(f.Hub,r.ID,nil))
		t.Cleanup(conn.Close)
		sub := must(conn.SubscribeSync(r.Subject))
		check(conn.FlushTimeout(5*time.Second))
		f.activateDirect(a,r,conn,sub)
		result.reply = func(subject,value string) { check(conn.Publish(subject,[]byte(value))); check(conn.FlushTimeout(5*time.Second)) }
		result.read = func()(string,string) {
			for {
				m := must(sub.NextMsg(25*time.Second))
				if m.Header.Get(bus.ConnectionProbeHeader) != "" { result.reply(m.Reply,"done"); continue }
				return eventID(m.Data),m.Reply
			}
		}
	} else {
		conn, _, err := a.socket(f,r.ID)
		check(err)
		t.Cleanup(func(){ conn.Close() })
		check(conn.WriteJSON(map[string]any{"op":"sub","sid":1,"subject":r.Subject}))
		// Force the socket to answer after the successful subscription.
		check(conn.WriteJSON(map[string]any{"op":"sub","sid":2,"subject":"notifications.envoy.deliver.registered.invalid"}))
		var refusal struct{ Op, Code string }
		check(conn.SetReadDeadline(time.Now().Add(10*time.Second)))
		check(conn.ReadJSON(&refusal))
		require(refusal.Op=="err" && refusal.Code=="subject_not_granted","socket did not acknowledge ordered subscription: %+v",refusal)
		a.activate(f,r)
		result.read = func()(string,string) {
			var msg struct { Op,Subject,Reply string; Data []byte }
			check(conn.SetReadDeadline(time.Now().Add(25*time.Second)))
			check(conn.ReadJSON(&msg))
			require(msg.Op=="msg" && msg.Subject==r.Subject,"unexpected socket output %+v", msg)
			return eventID(msg.Data),msg.Reply
		}
		result.reply = func(subject,value string) { check(conn.WriteJSON(map[string]any{"op":"pub","subject":subject,"data":[]byte(value)})) }
	}
	return result
}

func (r mountedRecipient) expect(event string) string {
	got,reply := r.read()
	require(got==event && reply!="","wire returned event %s, want %s; missing reply %t",got,event,reply=="")
	return reply
}

func valueFile(file string) string { return strings.TrimSpace(string(must(os.ReadFile(file)))) }

func fenceFixtureConfig(t *testing.T) fenceFixture {
	t.Helper()
	var cfg fenceFixture
	path := os.Getenv("LISTENER_FENCE_FIXTURE")
	if path == "" { t.Fatal("LISTENER_FENCE_FIXTURE is required for this isolated mounted probe") }
	check(json.Unmarshal(must(os.ReadFile(path)),&cfg))
	require(cfg.Transport=="nats" || cfg.Transport=="socket","invalid fixture transport")
	require(cfg.Case=="graceful" || cfg.Case=="force" || cfg.Case=="expired" || cfg.Case=="phase-only","invalid mounted stop case")
	require(filepath.IsAbs(cfg.Kubeconfig) && strings.HasPrefix(cfg.Context,"kind-listener-fence-") && strings.HasPrefix(cfg.Namespace,"fence-proof-") && cfg.FencerPod!="" && cfg.FencerContainer!="","refuse an unverified disposable Kubernetes fixture")
	// The fencer command is only invoked under an explicit kubeconfig and a
	// loopback kind API. The caller cannot point this test at a serving cluster.
	u := must(url.Parse(strings.TrimSpace(string(must(cfg.kube(t.Context(),"config","view","--minify","-o","jsonpath={.clusters[0].cluster.server}").Output())))))
	require(u.Scheme=="https" && (u.Hostname()=="127.0.0.1" || u.Hostname()=="::1"),"Kubernetes API must be the local disposable kind cluster")
	marker := must(cfg.kube(t.Context(),"get","namespace",cfg.Namespace,"-o",`jsonpath={.metadata.labels.theorem\.dev/listener-fence-fixture}`).Output())
	require(string(marker)=="true","namespace has no disposable listener fence fixture marker")
	for _, origin := range []string{cfg.Target.Listener,cfg.Survivor.Listener,cfg.Target.Hub,cfg.Survivor.Hub,cfg.DispatchURL,cfg.ControlURL,cfg.FencerBroker} {
		require(fixtureFenceHost(must(url.Parse(origin)).Hostname()),"refuse non-fixture origin %q",origin)
	}
	for _, dsn := range []string{cfg.Target.BrokerDatabaseURLFile,cfg.DispatchDatabaseURLFile} {
		db := must(pgx.ParseConfig(valueFile(dsn)))
		require(fixtureFenceHost(db.Host),"refuse non-fixture PostgreSQL host %q",db.Host)
		for _, fallback := range db.Fallbacks {
			require(fixtureFenceHost(fallback.Host),"refuse non-fixture PostgreSQL fallback %q",fallback.Host)
		}
	}
	require(cfg.Target.Project!=cfg.Target.OtherProject && cfg.Target.Project==cfg.Survivor.Project && cfg.Target.OtherProject==cfg.Survivor.OtherProject,"expected one shared fresh public P and independent public Q")
	return cfg
}

func fixtureFenceHost(host string) bool {
	return strings.HasPrefix(host,"fence-proof-") || host=="127.0.0.1" || host=="::1"
}

func (c fenceFixture) kube(ctx context.Context,args ...string) *exec.Cmd {
	return exec.CommandContext(ctx,"kubectl",append([]string{"--kubeconfig",c.Kubeconfig,"--context",c.Context,"--namespace",c.Namespace},args...)...)
}

func (c fenceFixture) control(ctx context.Context, id, mode string) []proxyEvent {
	var result []proxyEvent
	body := must(json.Marshal(map[string]string{"registration_id":id,"mode":mode}))
	req := must(http.NewRequestWithContext(ctx,"POST",c.ControlURL+"/fixture-control",strings.NewReader(string(body))))
	req.Header.Set("Authorization","Bearer "+valueFile(c.ControlTokenFile))
	req.Header.Set("Content-Type","application/json")
	response := must(http.DefaultClient.Do(req))
	defer response.Body.Close()
	require(response.StatusCode==200,"fixture broker proxy control HTTP %d",response.StatusCode)
	check(json.NewDecoder(response.Body).Decode(&result))
	return result
}

func awaitProbe(ctx context.Context, label string, condition func() bool) {
	tick := time.NewTicker(75*time.Millisecond)
	defer tick.Stop()
	for !condition() {
		select {
		case <-ctx.Done(): panic(fmt.Sprintf("timed out waiting for %s: %v",label,ctx.Err()))
		case <-tick.C:
		}
	}
}

func (c fenceFixture) waitEvent(ctx context.Context, id string, seq uint64, op, action, disposition string) (match proxyEvent) {
	awaitProbe(ctx,fmt.Sprintf("%s %s of registration=%s seq=%d",action,op,id,seq),func()bool {
		for _, ev := range c.control(ctx,"","") {
			if ev.Write.Registration==id && ev.Write.Sequence==seq && ev.Op==op && ev.Action==action &&
				(disposition=="*" || ev.Disposition==disposition) { match=ev; return true }
		}
		return false
	})
	return match
}

type mountedSource struct {
	event, lifetime string
	seq             uint64
}

// The edge only accepts directed messages on /send. A structured payload is
// part of the real persisted envelope, and the final writer independently
// includes its project in the journal. The survivor's Q-only credential and
// session ensure its journal does not also include P; target A admits both.
func mountedSend(f fixture, target string) mountedSource {
	writer := load(f.Writer)
	nonce := uuid.NewString()
	payload := string(must(json.Marshal(map[string]string{"project": f.Project})))
	var answer listenerwire.SendResponse
	writer.post(f.Listener, "/v1/messages/send", listenerwire.SendRequest{
		TargetSession: target,
		MessageBody: listenerwire.MessageBody{
			Source: "agent", SourceSession: writer.session, Message: nonce,
			IdempotencyKey: nonce, Payload: &payload,
		},
	}, &answer)
	require(answer.EventID != "" && answer.Recipient == target && answer.Topic != "",
		"directed send did not return the exact recipient and stored event")
	audit := must(nats.Connect(f.Hub, must(nats.NkeyOptionFromSeed(f.AuditSeedFile)), nats.NoReconnect(), nats.Timeout(5*time.Second)))
	defer audit.Close()
	js := must(audit.JetStream(nats.MaxWait(5*time.Second)))
	info := must(js.StreamInfo(bus.Stream))
	lifetime := info.Config.Metadata[bus.StreamIDMetadataKey]
	stored := must(js.GetLastMsg(bus.Stream, answer.Topic))
	var persisted struct {
		Topic   string
		Payload *string
	}
	check(json.Unmarshal(stored.Data, &persisted))
	require(lifetime != "" && stored.Sequence > 0 && stored.Subject == answer.Topic &&
		persisted.Topic == answer.Topic && persisted.Payload != nil && *persisted.Payload == payload &&
		eventID(stored.Data) == answer.EventID,
		"JetStream did not preserve exact directed event %s, project %s and recipient %s", answer.EventID, f.Project, target)
	return mountedSource{event: answer.EventID, lifetime: lifetime, seq: stored.Sequence}
}

func mountedPromiseProjects(ctx context.Context, db *pgx.Conn, source mountedSource, registration, transport string) ([]string, string) {
	var projects []string
	var uid string
	check(db.QueryRow(ctx, `select promise.projects, publisher.pod_uid
		from oauth_delivery_promises promise
		join oauth_delivery_publishers publisher on publisher.id = promise.publisher
		where promise.registration = $1 and promise.stream_lifetime = $2
		  and promise.stream_sequence = $3 and promise.transport = $4`,
		registration, source.lifetime, int64(source.seq), transport).Scan(&projects, &uid))
	require(len(projects) > 0 && uid != "", "journal query did not identify a public promise and publisher Pod")
	return projects, uid
}

func (c fenceFixture) publisherRuntime(ctx context.Context, name, container string) (string, string, int) {
	var pod struct {
		Metadata struct{ UID string }
		Status struct {
			ContainerStatuses []struct {
				Name, ContainerID string
				RestartCount int
				State struct{ Running *struct{} }
			}
		}
	}
	check(json.Unmarshal(must(c.kube(ctx,"get","pod",name,"-o","json").Output()), &pod))
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == container && status.State.Running != nil {
			return pod.Metadata.UID, status.ContainerID, status.RestartCount
		}
	}
	return pod.Metadata.UID, "", 0
}

func TestTheVisibilitySwitchWaitsForAFencedPublisher(t *testing.T) {
	c := fenceFixtureConfig(t)
	ctx,cancel := context.WithTimeout(t.Context(),4*time.Minute)
	defer cancel()
	brokerDB := must(pgx.Connect(ctx,valueFile(c.Target.BrokerDatabaseURLFile)))
	defer brokerDB.Close(context.Background())
	dispatchDB := must(pgx.Connect(ctx,valueFile(c.DispatchDatabaseURLFile)))
	defer dispatchDB.Close(context.Background())
	a := mountedRecipientFor(t,c.Target,c.Target.A,c.Transport)
	// Writers are live through the same production prepare, channel proof and
	// subscribe path as recipients; no observer grant may publish their sends.
	mountedRecipientFor(t,c.Target,c.Target.Writer,c.Transport)
	mountedRecipientFor(t,c.Survivor,c.Survivor.Writer,c.Transport)
	b := mountedRecipientFor(t,c.Target,c.Target.B,c.Transport)
	survivor := mountedRecipientFor(t,c.Survivor,c.Survivor.A,c.Transport)
	survivorP := mountedRecipientFor(t,c.Survivor,c.Survivor.B,c.Transport)
	require(survivor.actor.session != survivorP.actor.session, "survivor Q recipient and P trigger use the same session")
	targetProjects := []string{c.Target.Project, c.Target.OtherProject}
	slices.Sort(targetProjects)
	require(slices.Equal(a.registration.Projects, targetProjects), "target registration %s has projects %v, want P and Q", a.registration.ID, a.registration.Projects)
	require(slices.Equal(survivor.registration.Projects, []string{c.Target.OtherProject}),
		"survivor registration %s has projects %v, want only Q", survivor.registration.ID, survivor.registration.Projects)
	for _, recipient := range []mountedRecipient{b, survivorP} {
		require(slices.Equal(recipient.registration.Projects, []string{c.Target.Project}),
			"registration %s has projects %v, want only P", recipient.registration.ID, recipient.registration.Projects)
	}
	q := c.Survivor
	q.Project = q.OtherProject
	var survivorUID string
	qFrame := func() {
		source := mountedSend(q,survivor.actor.session)
		survivor.reply(survivor.expect(source.event),"done")
		projects, uid := mountedPromiseProjects(ctx,brokerDB,source,survivor.registration.ID,c.Transport)
		require(slices.Equal(projects, []string{q.Project}), "survivor Q event %s entered journal with projects %v", source.event, projects)
		require(survivorUID == "" || survivorUID == uid, "Q no longer comes from the original survivor Pod")
		survivorUID = uid
		c.Survivor.awaitFloor(survivor.registration, source.seq)
	}
	qFrame()
	var triggerUID string
	check(brokerDB.QueryRow(ctx,`select p.pod_uid from oauth_delivery_registrations r
		join oauth_delivery_publishers p on p.id=r.publisher where r.id=$1 and r.active`,survivorP.registration.ID).Scan(&triggerUID))
	require(triggerUID == survivorUID, "survivor P trigger and Q wire are on different Pods")
	// A pre-admission read failure must leave this exact source retryable.
	c.control(ctx,a.registration.ID,"refuse-begin")
	first := mountedSend(c.Target,a.actor.session)
	id,seq := first.event,first.seq
	c.waitEvent(ctx,a.registration.ID,seq,"begin","refuse-begin","")
	var n int
	check(brokerDB.QueryRow(ctx,`select count(*) from oauth_delivery_promises where registration=$1 and stream_sequence=$2`,a.registration.ID,int64(seq)).Scan(&n))
	require(n==0,"failure before real journal admission still created %d promises",n)
	c.control(ctx,a.registration.ID,"normal")
	a.reply(a.expect(id),"done")
	c.Target.awaitFloor(a.registration,seq)
	accepted := c.waitEvent(ctx,a.registration.ID,seq,"begin","normal","admitted")
	state := func(attempt string) string {
		var result string
		check(brokerDB.QueryRow(ctx,`select disposition from oauth_delivery_promises where id=$1`,attempt).Scan(&result))
		return result
	}
	awaitProbe(ctx,"affirmative acceptance",func()bool { return state(accepted.Attempt)=="accepted" })
	projects, _ := mountedPromiseProjects(ctx,brokerDB,first,a.registration.ID,c.Transport)
	require(slices.Contains(projects,c.Target.Project),"first accepted send did not journal P: %v",projects)
	c.control(ctx,a.registration.ID,"drop-settle")
	second := mountedSend(c.Target,a.actor.session)
	id2,seq2 := second.event,second.seq
	reply := a.expect(id2) // Independent observation of actual NATS or socket bytes.
	lost := c.waitEvent(ctx,a.registration.ID,seq2,"settle","drop-settle","")
	require(state(lost.Attempt)=="pending","missing receipt did not leave a real pending row")
	projects, _ = mountedPromiseProjects(ctx,brokerDB,second,a.registration.ID,c.Transport)
	require(slices.Contains(projects,c.Target.Project),"lost settlement did not journal P: %v",projects)
	a.reply(reply,"nak")
	retry := c.waitEvent(ctx,a.registration.ID,seq2,"begin","drop-settle","*")
	c.control(ctx,a.registration.ID,"normal")
	// A later Q marker on the same wire detects a second send of id2. Target
	// A's record adds P to the actual journal inventory, so wait for this
	// marker's acceptance before preparing P. The separate survivor stays Q-only.
	localQ := c.Target
	localQ.Project = localQ.OtherProject
	before := mountedSend(localQ,a.actor.session)
	observed, markerReply := a.read()
	if observed == id2 {
		t.Fatal("listener-fence matched control: second write of the original lost-settlement event")
	}
	require(observed == before.event && markerReply != "", "same target wire returned %s, want Q marker %s and reply", observed, before.event)
	a.reply(markerReply,"done")
	projects, _ = mountedPromiseProjects(ctx,brokerDB,before,a.registration.ID,c.Transport)
	require(slices.Equal(projects, targetProjects), "target same-wire Q event %s entered journal with projects %v, want %v", before.event, projects, targetProjects)
	marker := c.waitEvent(ctx,a.registration.ID,before.seq,"begin","normal","admitted")
	awaitProbe(ctx,"same-wire marker acceptance before preparing P",func()bool { return state(marker.Attempt)=="accepted" })
	require(retry.Disposition=="pending" && retry.Write==lost.Write,"source redelivery bypassed or changed its pending promise")
	c.control(ctx,b.registration.ID,"hold-begin")
	heldSource := mountedSend(c.Target,b.actor.session)
	heldID,seq3 := heldSource.event,heldSource.seq
	held := c.waitEvent(ctx,b.registration.ID,seq3,"begin","hold-begin","admitted")
	require(held.Publisher==lost.Publisher && held.Publisher==accepted.Publisher,"fixture frames did not use the same actual Pod admission")
	var name, namespace, uid, publisherContainer string
	check(brokerDB.QueryRow(ctx,`select pod_name,pod_namespace,pod_uid,pod_container from oauth_delivery_publishers where id=$1`,held.Publisher).Scan(&name,&namespace,&uid,&publisherContainer))
	require(name!="" && namespace==c.Namespace && uid!="","publisher identity outside disposable fixture")
	projects, heldUID := mountedPromiseProjects(ctx,brokerDB,heldSource,b.registration.ID,c.Transport)
	require(slices.Contains(projects,c.Target.Project) && heldUID == uid && survivorUID != uid,
		"P hold did not name the target Pod and P, or the survivor used that same Pod")
	prove := must(json.Marshal(oauthwire.DeliveryFenceRequest{Publisher:held.Publisher}))
	refused := must(http.NewRequestWithContext(ctx,"POST",c.ControlURL+oauthwire.DeliveryFencePath,bytes.NewReader(prove)))
	refused.Header.Set("Authorization","Bearer "+valueFile(c.PublisherHTTPTokenFile))
	refused.Header.Set("Content-Type","application/json")
	answer := must(http.DefaultClient.Do(refused))
	answer.Body.Close()
	require(answer.StatusCode==403,"actual publisher account reached fencer route: HTTP %d",answer.StatusCode)
	var revision int64
	check(dispatchDB.QueryRow(ctx,`insert into project_privacy_preparations(project_key,revision,state,asked_by,asked_at) values ($1,1,'preparing','mounted-fence-fixture',now()) returning revision`,c.Target.Project).Scan(&revision))
	getState := func() string {
		req := must(http.NewRequestWithContext(ctx,"GET",c.DispatchURL+"/api/v2/projects/"+url.PathEscape(c.Target.Project)+"/privacy-state",nil))
		req.Header.Set("Authorization","Bearer "+valueFile(c.DispatchTokenFile))
		response := must(http.DefaultClient.Do(req))
		defer response.Body.Close()
		require(response.StatusCode==200,"real Dispatch privacy read HTTP %d",response.StatusCode)
		var result struct { Project,State string; Revision int64 }
		check(json.NewDecoder(response.Body).Decode(&result))
		require(result.Project==c.Target.Project && result.Revision==revision,"wrong real preparation %+v",result)
		return result.State
	}
	require(getState()=="preparing","real Dispatch privacy-state does not name the preparation")
	acknowledged := func() bool {
		var exists bool
		check(dispatchDB.QueryRow(ctx,`select exists (select 1 from project_privacy_acks where project_key=$1 and revision=$2 and store='envoy-listener' and held='held')`,c.Target.Project,revision).Scan(&exists))
		return exists
	}
	trigger := mountedSend(c.Survivor,survivorP.actor.session)
	awaitProbe(ctx,"real listener fleet cutoff",func()bool {
		var closed bool
		check(brokerDB.QueryRow(ctx,`select exists (select 1 from oauth_delivery_privacy_gate where project=$1 and closed_revision=$2)`,c.Target.Project,revision).Scan(&closed))
		return closed
	})
	check(brokerDB.QueryRow(ctx,`select count(*) from oauth_delivery_promises
		where registration=$1 and stream_lifetime=$2 and stream_sequence=$3 and transport=$4`,
		survivorP.registration.ID,trigger.lifetime,int64(trigger.seq),c.Transport).Scan(&n))
	require(n == 0, "survivor's preparing-P trigger acquired a write promise")
	require(!acknowledged(),"real Dispatch recorded acknowledgement while the writer still owed a promise")
	qFrame() // The same survivor wire still carries Q while P is preparing.
	actual, runningID, restarts := c.publisherRuntime(ctx,name,publisherContainer)
	require(actual==uid && runningID!="","Kubernetes admission no longer names this exact running Pod and publisher")
	if c.RestartBeforeFence {
		check(c.kube(ctx,"exec",name,"-c",publisherContainer,"--","/bin/sh","-c","kill -TERM 1").Run())
		awaitProbe(ctx,"fresh publisher admission for the same Kubernetes UID",func()bool {
			var fresh bool
			check(brokerDB.QueryRow(ctx,`select exists (select 1 from oauth_delivery_publishers where pod_uid=$1 and id<>$2 and superseded_at is null)`,uid,held.Publisher).Scan(&fresh))
			currentUID, currentID, currentRestarts := c.publisherRuntime(ctx, name, publisherContainer)
			require(currentUID == uid, "restart replaced Pod UID %s with %s", uid, currentUID)
			if !fresh || currentID == "" || currentID == runningID || currentRestarts <= restarts {
				return false
			}
			t.Logf("Pod %s restarted publisher %s -> %s (%d -> %d)", uid, runningID, currentID, restarts, currentRestarts)
			runningID = currentID
			return true
		})
		require(state(held.Attempt)=="pending" && state(lost.Attempt)=="pending" && !acknowledged(),"a container restart settled or acknowledged the Pod's pending promises")
	}
	fencer := []string{"listener-fence"}
	if c.Case=="expired" || c.Case=="phase-only" {
		fencer = []string{"env","FENCE_FIXTURE_WATCH_FAULT="+c.Case,"listener-fence-fixture"}
	}
	args := append([]string{"exec",c.FencerPod,"-c",c.FencerContainer,"--"},fencer...)
	command := c.kube(ctx,append(args,"-broker",c.FencerBroker,"-publisher",held.Publisher,"-broker-token-file",c.FencerToken,"-grace-seconds","40")...)
	var trace bytes.Buffer
	command.Stdout,command.Stderr = &trace,&trace
	check(command.Start())
	if c.Case=="force" || c.Case=="graceful" {
		awaitProbe(ctx,"positive-grace Terminating Pod with its known publisher still running",func()bool {
			out,err := c.kube(ctx,"get","pod",name,"-o","jsonpath={.metadata.deletionTimestamp}").Output()
			if err!=nil || len(out)==0 { return false }
			actual, currentID, _ := c.publisherRuntime(ctx,name,publisherContainer)
			return actual==uid && currentID==runningID
		})
		require(state(held.Attempt)=="pending" && state(lost.Attempt)=="pending" && !acknowledged(),"a still-running Terminating Pod settled or acknowledged a promise")
	}
	if c.Case=="force" {
		check(c.kube(ctx,"delete","pod",name,"--force","--grace-period=0","--wait=false").Run())
	}
	stopErr := command.Wait()
	t.Logf("fencer command trace: %s",trace.String())
	c.control(ctx,b.registration.ID,"normal")
	if c.Case=="graceful" {
		if stopErr!=nil { t.Fatalf("real graceful fencer failed: %v",stopErr) }
		require(state(held.Attempt)=="fenced_unknown" && state(lost.Attempt)=="fenced_unknown" && state(accepted.Attempt)=="accepted","fence reclassified a write or failed to settle exact pending writes")
		var sealed string
		check(brokerDB.QueryRow(ctx,`select receipt::text from oauth_delivery_pod_retirements r join oauth_delivery_publishers p
			on p.pod_issuer=r.pod_issuer and p.pod_uid=r.pod_uid where p.id=$1`,held.Publisher).Scan(&sealed))
		var receipt oauthwire.DeliveryFenceReceipt
		check(json.Unmarshal([]byte(sealed),&receipt))
		require(receipt.RunningID==runningID && receipt.Running.UID==uid && receipt.Terminal.UID==uid && receipt.NotFoundHTTP==404 &&
			receipt.Terminal.FullyTerminated(publisherContainer,receipt.RunningID),
			"saved stop receipt lacks the exact running-to-terminated transition")
		awaitProbe(ctx,"real revision-specific Dispatch acknowledgement",acknowledged)
	} else {
		require(stopErr!=nil,"%s produced a positive stop receipt",c.Case)
		var retiredWithoutReceipt bool
		check(brokerDB.QueryRow(ctx,`select exists (select 1 from oauth_delivery_pod_retirements r join oauth_delivery_publishers p
			on p.pod_issuer=r.pod_issuer and p.pod_uid=r.pod_uid where p.id=$1 and r.receipt is null)`,held.Publisher).Scan(&retiredWithoutReceipt))
		require(retiredWithoutReceipt,"fencer did not authenticate or reach exact retirement")
		switch c.Case {
		case "expired":
			require(strings.Contains(trace.String(),"watch ended or expired"),"expired cursor did not reach the watch: %s",trace.String())
		case "phase-only":
			require(strings.Contains(trace.String(),"publisher left running without same-ID"),"phase-only update did not reach the watch: %s",trace.String())
		case "force":
			require(strings.Contains(trace.String(),"without complete watched terminal status") || strings.Contains(trace.String(),"grace period changed"),"force delete did not reach the watch: %s",trace.String())
		}
		require(state(held.Attempt)=="pending" && state(lost.Attempt)=="pending" && state(accepted.Attempt)=="accepted" && !acknowledged(),"%s settled or acknowledged unproved stop",c.Case)
	}
	qFrame()
	t.Logf("%s %s uid=%s revision=%d accepted=%s written-without-receipt=%s held=%s",c.Transport,c.Case,uid,revision,id,id2,heldID)
}
