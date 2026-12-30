//go:build unix

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/testwait"
)

const restoredMark = "people: the login's database counts as restored, so no access list in it counts until Dispatch has answered again"

func TestARestoredListLetsNobodyInBeforeDispatchHasAnswered(t *testing.T) {
	t.Parallel()
	const columns = `generation, signed_record, body, contact_at, begun_contact_at, lost, epoch, fresh_after, pending_cuts`
	for name, startToRestore := range map[string]func(*testing.T, *peopleStand) *brokerProcess{
		"at-the-hub-without-the-keys": func(t *testing.T, s *peopleStand) *brokerProcess {
			s.start(t, []string{restores, config.NATSAccessKeysVariable + "="})
			return s.brokers[0]
		},
		"without-a-hub": func(t *testing.T, s *peopleStand) *brokerProcess {
			s.start(t)
			alone := s.startWithoutAHub(t, restores, config.NATSLoginDatabaseVariable+"="+s.login.Config().ConnString())
			s.brokers = []*brokerProcess{alone}
			return alone
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newPeopleStand(t)
			p := s.session(t, "ses_restored_list")
			token := s.nativeToken(t, p)
			p.inAt(t, s.hubs[0].URL(), token).Close()
			execute := func(statement string) {
				t.Helper()
				if _, err := s.login.Exec(t.Context(), statement); err != nil {
					t.Fatal(err)
				}
			}
			marked := func() bool {
				t.Helper()
				var is bool
				if err := s.login.QueryRow(t.Context(), `select fresh_after is not null from dispatch_access_state`).Scan(&is); err != nil {
					t.Fatal(err)
				}
				return is
			}
			confirm := func(number int64, named string) {
				t.Helper()
				s.source.applyProjects(t, number, []accesswire.Project{
					{Key: project, State: accesswire.Private, Named: []string{named}}, {Key: otherProject, State: accesswire.Public},
				})
			}
			execute(`create table backup as select ` + columns + ` from dispatch_access_state`)
			confirm(11, keepsP)

			restoring := startToRestore(t, s)
			testwait.Holds(10*time.Second, 50*time.Millisecond, marked)
			confirm(12, keepsP)
			if testwait.Holds(3*time.Second, 50*time.Millisecond, marked) {
				t.Fatal("fresh-answer-stays: the process in restore refuses an answer from after its mark")
			}
			execute(`update dispatch_access_state set (` + columns + `) = (select ` + columns + ` from backup)`)
			testwait.Holds(10*time.Second, 50*time.Millisecond, marked)
			if marks := len(recordsWith(restoring.Log(), restoredMark, nil)); marks != 2 {
				t.Errorf("one-line-a-mark: the process in restore logged %d marks, want one at its start and one after the restore", marks)
			}

			s.startBoth(t)
			s.untilEachCopyDecides(t, refusedFor("access_list_unread"), func() {
				p.outAt(t, s.hubs[0].URL(), token, "by the restored list, which Dispatch has not confirmed")
			})
			confirm(13, person)
			s.untilEachCopyDecides(t, admittedSession, func() { p.inAt(t, s.hubs[0].URL(), token).Close() })
		})
	}
}
