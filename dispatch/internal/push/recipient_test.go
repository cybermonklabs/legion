package push

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"log/slog"
	"slices"
	"strings"
	"testing"
)

func TestSenderSkipsADeviceThatChangedHands(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	device := f.device(canonical, 0)
	f.pass()
	f.ask("For this login only?")
	f.reconcile()
	const newLogin = "other@example.test"
	f.exec(`insert into people (email, last_request_at) values ($1, $2)`, newLogin, f.clock.Now())
	f.exec(`update push_subscriptions set login = $1 where endpoint = $2`, newLogin, device.Endpoint)
	f.send()
	f.requests(0)
}

func TestSenderRefusesAStoredEndpointAfterTheOriginIsRemoved(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	device := f.device(canonical, 0)
	f.pass()
	f.ask("The deployment no longer allows the local push service?")
	f.reconcile()
	cfg := f.config()
	cfg.EndpointOrigins = nil
	var output bytes.Buffer
	cfg.Logger = slog.New(slog.NewTextHandler(&output, nil))
	f.sender = NewSender(cfg)
	f.send()
	f.requests(0)
	lines := output.String()
	digest := sha256.Sum256([]byte(device.Endpoint))
	if !strings.Contains(lines, "status=400") || !strings.Contains(lines, "host=127.0.0.1") ||
		!strings.Contains(lines, base64.RawURLEncoding.EncodeToString(digest[:])) || strings.Contains(lines, device.Endpoint) {
		t.Fatal("endpoint refusal should report a 400 with its safe identifier and host")
	}
}

func TestTheSenderSendsNoNoticeOfAProjectThatItsPersonLost(t *testing.T) {
	t.Parallel()
	hide := `update projects set visibility = 'private' where key = 'PUSH'`
	for name, tc := range map[string]struct{ before, lose string }{
		"the project turns private": {lose: hide},
		"the person is taken off the list": {
			before: `insert into project_access (project_key, principal_kind, principal, added_by) values ('PUSH', 'person', '` + subscriberLogin + `', '{"kind":"user","id":"owner@example.test"}');` + hide,
			lose:   `delete from project_access where project_key = 'PUSH' and principal = '` + subscriberLogin + `'`,
		},
		"control: nothing is lost": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSenderTest(t)
			f.exec(`insert into people (email) values ('owner@example.test')`)
			f.exec(`update projects set owner = 'owner@example.test' where key = 'PUSH'`)
			f.exec(`insert into projects (key, name, default_assignee) values ('OPEN', 'Open fixture', $1)`, subscriberLogin)
			f.exec(`insert into issues (key, project_key, number, title, created_by, rank) values ('OPEN-1', 'OPEN', 1, 'Open plan', '{"kind":"user","id":"author"}', 'U')`)
			if tc.before != "" {
				f.exec(tc.before)
			}
			f.device(canonical, 0)
			f.pass()
			f.requests(0)
			hidden := f.ask("In the lost project?")
			f.reconcile()
			if n := f.number(`select count(*) from push_deliveries where ask_id = $1 and sent_at is null`, hidden); n != 1 {
				t.Fatalf("the notice is queued %d times, want once", n)
			}
			if tc.lose == "" {
				f.send()
				f.requests(1)
				return
			}
			f.exec(tc.lose)
			f.send()
			f.requests(0)
			f.pass()
			f.requests(0)
			f.exec(`insert into asks (issue_key, author, question) values ('OPEN-1', '{"kind":"user","id":"author"}', 'In the open project?')`)
			f.pass()
			m := readNotification(t, f.requests(1)[0])
			if m.AppBadge == nil || *m.AppBadge != 1 || slices.Contains(m.Notification.Data.Waiting, hidden) || len(m.Notification.Data.Waiting) != 1 || m.Notification.Body != "In the open project?" {
				t.Errorf("the next push is %+v, want one question of OPEN alone", m)
			}
		})
	}
}
