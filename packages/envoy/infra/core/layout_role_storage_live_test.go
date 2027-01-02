package core_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/topology"
)

// The role service's storage identity does its work across the accounts, as the auth service admits
// it at each step: it sits in the role account; its watch on the leases, a push consumer in the
// leases' account, gives it more values than fit without flow control and then a new one; it puts a
// copy of role mail, reads it and purges it by its subject and sequence; it writes a group's record
// and reads it; it marks a role's holder twice and reads the last mark through a consumer of its own
// name on the notification stream, delivered under its mark inbox; and the server tells it when its
// login ends. Its publish of that stream's barrier, a push to a session, a direct get of a session's
// newest value in fan-out's state, and a direct get of a group's record and a consumer on that bucket
// are refused by its grant, and the last two also have no way out of the role account for a client
// there that may send any request. So are a consumer of its own name on a notification that is no
// mark and a stored-message get of the notification stream.
func TestTheRoleServicesStorageWorksAcrossTheAccounts(t *testing.T) {
	t.Parallel()
	leases, groups, mailbox := kvStream(bus.RoleLeasesBucket), kvStream(bus.RoleGroupsBucket), topology.RoleMailStreamOf("ACME", "reviewer")
	leaseKeys, groupKeys := "$KV."+bus.RoleLeasesBucket+".", "$KV."+bus.RoleGroupsBucket+"."
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			sides, added := storeSides(t, natsLayout(t, step), leases, mailbox.Name(), groups, fanoutStream, bus.Stream)
			probe := fixture(reviewed.IdentityReadinessProbe, natslayout.RoleAccount)
			r := startStepRig(t, step, nil, "", append(added, probe)...)
			side := func(stream string) *natsgo.Conn {
				return static(t, r.s.url, sides[stream].name, sides[stream].seed).Conn
			}
			leaseSide := side(leases)
			createIn(t, leaseSide, leases, leaseKeys+">")
			mail := createIn(t, side(mailbox.Name()), mailbox.Name(), mailbox.Prefix()+">")
			bucket := createIn(t, side(groups), groups, groupKeys+">")
			fanoutSide := side(fanoutStream)
			createIn(t, fanoutSide, fanoutStream, fanoutKeys+">")
			newest, err := native.FanoutRowKey(0, "ses_a")
			require.NoError(t, err)
			storeOn(t, fanoutSide, fanoutKeys+newest, "secret")
			createIn(t, side(bus.Stream), bus.Stream, bus.StreamCarriedSubjects()...)
			c, err := service(t, r.s.url, natsgrant.KindRoleStorage, "", "")
			require.NoError(t, err, "the auth service refused the storage identity")
			require.Equal(t, natslayout.RoleAccount, r.s.account(t, c.Conn))

			t.Run("watch", func(t *testing.T) {
				const held = 10
				value := string(bytes.Repeat([]byte("v"), 500_000))
				for i := range held {
					storeOn(t, leaseSide, leaseKeys+"ACME.r"+strconv.Itoa(i), value)
				}
				kv, err := rigJetStream(t, c.Conn).KeyValue(rigContext(t), bus.RoleLeasesBucket)
				require.NoError(t, err)
				watch, err := kv.WatchAll(rigContext(t))
				require.NoError(t, err)
				for i := range held {
					entry := testwait.Receive(t, fmt.Sprintf("lease %d of %d on the watch", i+1, held), watch.Updates())
					require.NotNil(t, entry, "the watch ended its first values after %d", i)
				}
				require.Nil(t, testwait.Receive(t, "the end of the first values", watch.Updates()))
				storeOn(t, leaseSide, leaseKeys+"ACME.reviewer", "new")
				require.Equal(t, "new", string(testwait.Receive(t, "the new lease on the watch", watch.Updates()).Value()))
				require.NoError(t, watch.Stop())
			})
			t.Run("mail", func(t *testing.T) {
				subject := mailbox.Prefix() + "ACME.reviewer.m1"
				sequence := storeOn(t, c.Conn, subject, "for the reviewer")
				read := requireAPIAnswer(t, c.Conn, "$JS.API.STREAM.MSG.GET."+mailbox.Name(), []byte(`{"last_by_subj":"`+subject+`"}`))
				var answer struct {
					Message struct {
						Subject string `json:"subject"`
						Data    []byte `json:"data"`
					} `json:"message"`
				}
				require.NoError(t, json.Unmarshal(read.Data, &answer), "%s", read.Data)
				require.Equal(t, [2]string{subject, "for the reviewer"}, [2]string{answer.Message.Subject, string(answer.Message.Data)})
				purged := requireAPIAnswer(t, c.Conn, "$JS.API.STREAM.PURGE."+mailbox.Name(),
					[]byte(`{"filter":"`+subject+`","seq":`+strconv.FormatUint(sequence+1, 10)+`}`))
				require.True(t, succeeded(t, purged), "%s", purged.Data)
				require.Zero(t, streamMsgs(t, mail))
				requireRefusedPublish(t, c, mailbox.HoldBarrier(), "", []byte("a barrier"))
			})
			t.Run("groups", func(t *testing.T) {
				key := groupKeys + bus.RoleGroupSmall
				storeOn(t, c.Conn, key, "the last good value")
				read := requireAPIAnswer(t, c.Conn, "$JS.API.STREAM.MSG.GET."+groups, []byte(`{"last_by_subj":"`+key+`"}`))
				require.Contains(t, string(read.Data), `"subject":"`+key+`"`)
				require.Equal(t, groups, streamInfoName(t, requireAPIAnswer(t, c.Conn, "$JS.API.STREAM.INFO."+groups, nil).Data))
				wide := connectStatic(t, r.s.url, probe)
				get, create := "$JS.API.DIRECT.GET."+groups+"."+key, "$JS.API.CONSUMER.CREATE."+groups+".layout"
				body := []byte(`{"stream_name":"` + groups + `","config":{"name":"layout","ack_policy":"explicit"}}`)
				requireRefusedPublish(t, c, get, "", nil)
				requireRefusedPublish(t, c, create, "", body)
				requireNoRespondersTo(t, wide.Conn, get, nil)
				requireNoRespondersTo(t, wide.Conn, create, body)
				require.False(t, consumerExists(t, bucket, "layout"))
			})
			t.Run("newest", func(t *testing.T) {
				requireRefusedPublish(t, c, fanoutStreamGet+"."+fanoutKeys+newest, "", nil)
				requireRefusedPublish(t, c, "$JS.API.STREAM.MSG.GET."+fanoutStream, "", []byte(`{"last_by_subj":"`+fanoutKeys+newest+`"}`))
			})
			t.Run("push", func(t *testing.T) {
				live, err := native.SessionLiveSubject("ses_a", strings.Repeat("c", 64))
				require.NoError(t, err)
				requireRefusedPublish(t, c, live, "", []byte("mail waits"))
			})
			t.Run("holder mark", func(t *testing.T) {
				mark := bus.HolderFenceSubject("legion-acme-reviewer")
				storeOn(t, c.Conn, mark, "to ses_a")
				last := storeOn(t, c.Conn, mark, "to ses_b")
				reader, deliver := natsgrant.RoleStorageMarkReaders()[0], natsgrant.RoleStorageMarkInbox+".layout"
				marks, err := c.SubscribeSync(deliver)
				require.NoError(t, err)
				body := func(filter string) []byte {
					return []byte(`{"stream_name":"` + bus.Stream + `","action":"create","config":{"name":"` + reader + `","deliver_subject":"` + deliver +
						`","deliver_policy":"last_per_subject","ack_policy":"none","filter_subject":"` + filter + `","inactive_threshold":250000000,"direct":true}}`)
				}
				outside := "notifications.agent.p1.s1"
				requireRefusedPublish(t, c, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+reader+"."+outside, "", body(outside))
				requireRefusedPublish(t, c, "$JS.API.STREAM.MSG.GET."+bus.Stream, "", []byte(`{"last_by_subj":"`+mark+`"}`))
				requireAPIAnswer(t, c.Conn, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+reader+"."+mark, body(mark))
				delivered, err := marks.NextMsgWithContext(testwait.Context(t))
				require.NoError(t, err)
				meta, err := delivered.Metadata()
				require.NoError(t, err)
				require.Equal(t, []any{"to ses_b", last, bus.Stream, reader, mark}, []any{string(delivered.Data), meta.Sequence.Stream, meta.Stream, meta.Consumer, delivered.Subject})
			})
			t.Run("login", func(t *testing.T) {
				msg, err := c.Request(natsgrant.LoginSubject, nil, testwait.UntilGiveUp(t))
				require.NoError(t, err)
				var login struct {
					Data struct {
						Account string        `json:"account"`
						Expires time.Duration `json:"expires"`
					} `json:"data"`
				}
				require.NoError(t, json.Unmarshal(msg.Data, &login), "%s", msg.Data)
				require.Equal(t, natslayout.RoleAccount, login.Data.Account)
				require.Positive(t, login.Data.Expires, "%s", msg.Data)
			})
		})
	}
}
