package daemon

import (
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/testnatscallout"

	"github.com/cybermonklabs/legion/packages/daemon/internal/natsauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnkeys"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const (
	roleReports = "notifications.envoy.exceptions.notifications.role.>"

	reportedProject = "OTHER"
	reportedAccount = "system:serviceaccount:legion-other:legion-daemon"
)

type roleReportsAsked struct {
	sub  *nats.Subscription
	logs *syncBuffer
}

func askForRoleReports(t *testing.T, hub *testnatscallout.Hub, account string) roleReportsAsked {
	t.Helper()
	logs := &syncBuffer{}
	conn, err := natsauth.ConnectService([]string{hub.URL()}, tokenFile(t, testnkeys.ServiceToken(account, time.Now().Add(time.Hour))),
		natsauth.ServiceTokenFileKey, t.Name(), natsauth.LogEvents(slog.New(slog.NewTextHandler(logs, nil))))
	if err != nil {
		t.Fatalf("connect as the daemon %s: %v\nthe auth service's log:\n%s", account, err, hub.ServiceLog())
	}
	t.Cleanup(conn.Close)
	sub, err := conn.SubscribeSync(roleReports)
	if err != nil {
		t.Fatalf("subscribe to %s as the daemon %s: %v", roleReports, account, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the subscription of the daemon %s: %v", account, err)
	}
	return roleReportsAsked{sub: sub, logs: logs}
}

func (a roleReportsAsked) requireRefused(t *testing.T, who string) {
	t.Helper()
	var heard string
	testwait.Eventually(t, who+" to be refused the reports, or to hear one", func() bool {
		if message, err := a.sub.NextMsg(10 * time.Millisecond); err == nil {
			heard = string(message.Data)
			return true
		}
		return len(linesNaming(a.logs.String(), "NATS refused the daemon a permission", "operation=subscription", roleReports)) > 0
	})
	if heard != "" {
		t.Errorf("%s heard the report of a role message of project %s: %s", who, reportedProject, heard)
	}
}

func TestNoDaemonHearsAReportOfAFailedRoleMessage(t *testing.T) {
	t.Parallel()
	cfg := workflowConfig(t, "")
	hub := testnatscallout.Start(t, "daemon/-/-="+tokenAccount+" daemon/-/-="+reportedAccount, readServiceToken,
		testnatscallout.DaemonProjects(tokenAccount, cfg.Project), testnatscallout.DaemonProjects(reportedAccount, reportedProject))
	r := newScopedBusRigOn(t, cfg, hub)
	showGatedRoot(r, 1)
	r.boot()
	requireScopedIntake(r, hub, 1)

	admin := hub.Admin(t)
	reports := make(chan *nats.Msg, 8)
	if _, err := admin.ChanSubscribe(roleReports, reports); err != nil {
		t.Fatalf("subscribe to %s as the hub's admin: %v", roleReports, err)
	}
	if err := admin.Flush(); err != nil {
		t.Fatalf("flush the admin's subscription: %v", err)
	}
	own, another := askForRoleReports(t, hub, reportedAccount), askForRoleReports(t, hub, tokenAccount)

	listener := startIdleRigListener(t, hub.URL(), "example-host", "NATS_NKEY_SEED_FILE="+hub.AdminSeedFile())
	const text = "a text of project OTHER alone"
	status, answer := listener.publish(map[string]any{
		"topic": "notifications.role.legion-other-other-1-architect", "source": "agent", "message": "a role message of project OTHER", "payload": text,
	})
	if status != http.StatusNotFound {
		t.Fatalf("the publish to a role that nobody holds answered %d %s, want 404", status, answer)
	}
	report := testwait.Receive(t, "the listener's report of the role message that nobody took", reports)
	if !strings.Contains(string(report.Data), text) {
		t.Fatalf("control: the report on %s carries no text of the message: %s", report.Subject, report.Data)
	}

	own.requireRefused(t, "the daemon of the message's project")
	another.requireRefused(t, "the daemon of another project")
	if refused := withoutEarlierDelete(linesNaming(r.logs.String(), "NATS refused the daemon a permission")); len(refused) != 0 {
		t.Errorf("the booted daemon asked for what its login may not do:\n%s", strings.Join(refused, "\n"))
	}
}
