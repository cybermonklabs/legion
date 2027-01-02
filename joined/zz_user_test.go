package server_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type zzRan struct {
	code      int
	out, errs string
	took      time.Duration
}

func zzRun(t *testing.T, binary string, env []string, args ...string) zzRan {
	t.Helper()
	var out, errs bytes.Buffer
	command := exec.Command(binary, args...)
	command.Env, command.Stdout, command.Stderr = env, &out, &errs
	began := time.Now()
	err := command.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	ran := zzRan{command.ProcessState.ExitCode(), out.String(), errs.String(), time.Since(began).Round(time.Second)}
	t.Logf("$ %s %s\n  exit %d after %s\n  out: %s  err: %s", filepath.Base(binary), strings.Join(args, " "), ran.code, ran.took, ran.out, zzLast(ran.errs, 600))
	return ran
}

func zzLast(s string, n int) string {
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}

func (p *programs) zzProbeEnvironment(t *testing.T, sessionID string) []string {
	t.Helper()
	pod := "pod-of-" + sessionID
	registration, err := json.Marshal(map[string]string{"pod_token": p.mint(t, openWorkerAccount, brokerAudience, pod), "session": sessionID})
	require.NoError(t, err)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, p.broker+"/v1/oauth/exchange/pod-sessions", bytes.NewReader(registration))
	require.NoError(t, err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+p.mint(t, daemonAccount, brokerAudience, ""))
	status, body, err := answerOf(p.http, request)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status, "%s", body)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, cipherclient.RoleKeyFile), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}), 0o600))
	return []string{
		"NATS_URLS=" + p.hub, cipherclient.BrokerURLVar + "=" + p.broker, cipherclient.IdentityVar + "=" + cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar + "=" + p.tokenFile(t, openWorkerAccount, exchangeAudience, pod),
		cipherclient.KeyDirVar + "=" + dir, cipherclient.SessionVar + "=" + sessionID,
	}
}

type zzSent struct {
	PublicationID string `json:"publication_id"`
	Outcome       string `json:"outcome"`
	Reason        string `json:"reason"`
	EventID       string `json:"event_id"`
	Holder        string `json:"holder"`
}

func zzSentOf(t *testing.T, ran zzRan) (sent zzSent) {
	t.Helper()
	require.NoError(t, json.Unmarshal([]byte(ran.out), &sent), ran.out)
	return sent
}

func (p *programs) zzText(t *testing.T, bucket, key string) string {
	t.Helper()
	stored, err := p.stream.GetLastMsg("KV_"+bucket, "$KV."+bucket+"."+key)
	require.NoError(t, err)
	return string(stored.Data)
}

func (p *programs) zzGroup(t *testing.T, key string) roles.Group {
	t.Helper()
	text := p.zzText(t, bus.RoleGroupsBucket, key)
	require.Equal(t, text, p.zzText(t, bus.RoleGroupsCopyBucket, key), "the two buckets of %s", key)
	record, err := roles.DecodeGroup(key, []byte(text))
	require.NoError(t, err)
	return record
}

func zzPage(page native.RoleCatchupAnswer) string {
	text, _ := json.Marshal(page)
	return zzLast(string(text), 500)
}

func TestZZAPersonSendsAndAnOperatorLosesEachStore(t *testing.T) {
	p, holder := startSides(t)
	p.leaveTo(t, roles.Group{Side: roles.GroupService})
	envoyProbe, service := program(t, "envoy-probe", "envoy-probe"), program(t, "envoy-role-service", "role-service")
	sender := p.zzProbeEnvironment(t, "ses_prober")
	role := p.role(openProject)
	epoch := p.takes(t, holder, role)
	send := func(args ...string) zzRan {
		return zzRun(t, envoyProbe, sender, append([]string{"role-send", "--project", openProject, "--role", role}, args...)...)
	}

	first := send("--text", "first words")
	require.Zero(t, first.code)
	one := zzSentOf(t, first)
	again := send("--text", "first words", "--id", one.PublicationID)
	require.Zero(t, again.code)
	require.Equal(t, one.EventID, zzSentOf(t, again).EventID)
	other := send("--text", "other words", "--id", one.PublicationID)
	require.Equal(t, 3, other.code)
	require.Equal(t, "key_taken", zzSentOf(t, other).Reason)
	require.Equal(t, 2, send("--text", "x", "--id", "").code)
	hidden := zzRun(t, envoyProbe, sender, "role-send", "--project", privateProject, "--role", p.role(privateProject), "--text", "secret")
	require.Equal(t, 3, hidden.code)
	require.Equal(t, "topic_not_in_project", zzSentOf(t, hidden).Reason)
	page, err := holder.tryRead(t, role, epoch)
	require.NoError(t, err)
	t.Logf("the holder reads %s", zzPage(page))
	require.Len(t, page.Copies, 1)
	require.Contains(t, page.Copies[0].Body, "first words")

	operator := []string{"NATS_URLS=" + p.hub, "NATS_SERVICE_TOKEN_FILE=" + p.tokenFile(t, roleServiceAccount, hubAudience, "")}
	stranger := []string{"NATS_URLS=" + p.hub, "NATS_SERVICE_TOKEN_FILE=" + p.tokenFile(t, listenerAccount, hubAudience, "")}
	stood := p.zzGroup(t, bus.RoleGroupRest)
	change := func(env []string, args ...string) zzRan {
		return zzRun(t, service, env, append([]string{"change-group"}, args...)...)
	}
	require.Equal(t, 1, change(stranger, "--group", "rest", "--number", strconv.FormatUint(uint64(time.Now().Unix())+5_000_000, 10)).code, "a caller that is not the role service")
	require.Equal(t, 1, change(operator, "--group", "rest", "--side", "listener").code)
	require.Equal(t, 1, change(operator, "--group", "rest", "--number", "1").code)
	require.Equal(t, stood, p.zzGroup(t, bus.RoleGroupRest), "the record after three refusals")

	var both sync.WaitGroup
	ran := make([]zzRan, 2)
	base := uint64(time.Now().Unix()) + 1_000_000
	for i := range ran {
		both.Go(func() {
			ran[i] = change(operator, "--group", "rest", "--number", strconv.FormatUint(base+uint64(i+1)*1000, 10))
		})
	}
	both.Wait()
	began := time.Now()
	testwait.Until(t, "the two buckets to hold one record, after a minute pass at the latest", func() (string, bool) {
		first, second := p.zzText(t, bus.RoleGroupsBucket, bus.RoleGroupRest), p.zzText(t, bus.RoleGroupsCopyBucket, bus.RoleGroupRest)
		return first + " and " + second, first == second
	})
	t.Logf("the two buckets hold one record %s after the two changes", time.Since(began).Round(time.Second))
	now := p.zzGroup(t, bus.RoleGroupRest)
	t.Logf("two at once: exits [%d %d], number %d -> %d", ran[0].code, ran[1].code, stood.Number, now.Number)
	last := 0
	if ran[1].code == 0 {
		last = 1
	}
	require.Zero(t, ran[last].code, "neither change was written")
	require.Equal(t, base+uint64(last+1)*1000, now.Number, "the record of the change that was written last")
	if refused := ran[1-last]; refused.code != 0 {
		require.Equal(t, 1, refused.code)
		require.Regexp(t, "another writer was first|is too low", refused.errs)
	}

	_, err = p.stream.Publish("$KV."+bus.RoleGroupsCopyBucket+"."+bus.RoleGroupRest,
		[]byte(strings.Replace(p.zzText(t, bus.RoleGroupsBucket, bus.RoleGroupRest), strconv.FormatUint(now.Number, 10), strconv.FormatUint(now.Number-1, 10), 1)))
	require.NoError(t, err)
	require.NotEqual(t, p.zzText(t, bus.RoleGroupsBucket, bus.RoleGroupRest), p.zzText(t, bus.RoleGroupsCopyBucket, bus.RoleGroupRest), "the copy is behind")
	began = time.Now()
	testwait.Until(t, "the minute pass to write the record that counts over the lower one", func() (string, bool) {
		second := p.zzText(t, bus.RoleGroupsCopyBucket, bus.RoleGroupRest)
		return second, second == p.zzText(t, bus.RoleGroupsBucket, bus.RoleGroupRest)
	})
	t.Logf("the service repaired the copy %s after it was behind", time.Since(began).Round(time.Second))
	require.Equal(t, now, p.zzGroup(t, bus.RoleGroupRest), "the record with the higher number stays")

	rolestoretest.Delete(t, p.admin, "KV_"+bus.RoleLeasesBucket)
	noted := make(chan zzRan, 1)
	go func() { noted <- change(operator, "--leases-lost") }()
	time.Sleep(5 * time.Second)
	page, err = holder.tryRead(t, role, epoch)
	require.NoError(t, err)
	t.Logf("while the leases are gone the holder reads %s", zzPage(page))
	require.NotEqual(t, native.RoleCatchupResultSuperseded, page.Result)
	status, body := p.ask(t, p.open, role)
	t.Logf("while the leases are gone another session claims: %d %s", status, body)
	require.NotEqual(t, http.StatusOK, status)
	lost := <-noted
	require.Zero(t, lost.code)
	require.GreaterOrEqual(t, lost.took, 30*time.Second)
	require.Contains(t, lost.out, "The store can be made now.")
	rolestoretest.ProvisionMissing(t, p.cluster, p.admin)
	testwait.Until(t, "the holder to be told to claim again", func() (string, bool) {
		page, err := holder.tryRead(t, role, epoch)
		require.NoError(t, err)
		return zzPage(page), page.Result == native.RoleCatchupResultClaimAgain
	})
	second := testwait.Until(t, "the holder to hold the role again", func() (uint64, bool) {
		_, _ = p.heartbeat(t, holder)
		answer, err := holder.tryClaim(t, role)
		require.NoError(t, err)
		return answer.HolderEpoch, answer.Result == native.RoleClaimResultHeld
	})
	t.Logf("epoch %d -> %d", epoch, second)
	require.Greater(t, second, epoch)
	page, err = holder.tryRead(t, role, epoch)
	require.NoError(t, err)
	require.Equal(t, native.RoleCatchupResultSuperseded, page.Result, "the old epoch")
	page, err = holder.tryRead(t, role, second)
	require.NoError(t, err)
	t.Logf("after the loss of the leases the holder reads %s", zzPage(page))
	require.Len(t, page.Copies, 1)
	require.Contains(t, page.Copies[0].Body, "first words")

	for n := range topology.RoleMailStreams {
		rolestoretest.Delete(t, p.admin, n.Name())
	}
	during := send("--text", "words during the loss")
	require.NotZero(t, during.code, "a send while the mail is gone")
	lost = change(operator, "--store-lost")
	require.Zero(t, lost.code)
	rolestoretest.ProvisionMissing(t, p.cluster, p.admin)
	page = testwait.Until(t, "the holder to hear of the gap", func() (native.RoleCatchupAnswer, bool) {
		page, err := holder.tryRead(t, role, second)
		require.NoError(t, err)
		return page, page.Result == native.RoleCatchupResultPage && page.GapAt != 0
	})
	t.Logf("after the loss of the mail the holder reads %s", zzPage(page))
	require.Empty(t, page.Copies)
	repeat := testwait.Until(t, "the repeat of the send that failed to be stored", func() (zzRan, bool) {
		ran := send("--text", "words during the loss", "--id", zzSentOf(t, during).PublicationID)
		return ran, ran.code == 0
	})
	page, err = holder.tryRead(t, role, second)
	require.NoError(t, err)
	t.Logf("after the repeat %s the holder reads %s", zzSentOf(t, repeat).EventID, zzPage(page))
	require.Len(t, page.Copies, 1)
	require.Contains(t, page.Copies[0].Body, "words during the loss")
}
