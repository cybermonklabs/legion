package core_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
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
// copy of role mail, reads it and purges it by its subject and sequence; it writes and reads a
// sender's budget; and the server tells it when its login ends. Its publish of the role mailboxes'
// barrier, a direct get of fan-out's wake-key, and a direct get of a budget and a consumer on that
// bucket are refused by its grant, and the last two also have no way out of the role account for a
// client there that may send any request.
func TestTheRoleServicesStorageWorksAcrossTheAccounts(t *testing.T) {
	t.Parallel()
	leases, budgets := kvStream(bus.RoleLeasesBucket), kvStream(topology.SenderBudgetBucket)
	leaseKeys, budgetKeys := "$KV."+bus.RoleLeasesBucket+".", "$KV."+topology.SenderBudgetBucket+"."
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			sides, added := storeSides(t, natsLayout(t, step), leases, native.RoleMailboxStream, budgets, fanoutStream)
			probe := fixture(reviewed.IdentityReadinessProbe, natslayout.RoleAccount)
			r := startStepRig(t, step, nil, "", append(added, probe)...)
			side := func(stream string) *natsgo.Conn {
				return static(t, r.s.url, sides[stream].name, sides[stream].seed).Conn
			}
			leaseSide, budgetSide := side(leases), side(budgets)
			createIn(t, leaseSide, leases, leaseKeys+">")
			mail := createIn(t, side(native.RoleMailboxStream), native.RoleMailboxStream, native.RoleMailboxPrefix+">")
			budget := createIn(t, budgetSide, budgets, budgetKeys+">")
			fanoutSide := side(fanoutStream)
			createIn(t, fanoutSide, fanoutStream, fanoutKeys+">")
			storeOn(t, fanoutSide, fanoutKeys+native.WakeKeyKey, "secret")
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
				subject := native.RoleMailboxPrefix + "ACME.reviewer.m1"
				sequence := storeOn(t, c.Conn, subject, "for the reviewer")
				read := requireAPIAnswer(t, c.Conn, "$JS.API.STREAM.MSG.GET."+native.RoleMailboxStream, []byte(`{"last_by_subj":"`+subject+`"}`))
				var answer struct {
					Message struct {
						Subject string `json:"subject"`
						Data    []byte `json:"data"`
					} `json:"message"`
				}
				require.NoError(t, json.Unmarshal(read.Data, &answer), "%s", read.Data)
				require.Equal(t, [2]string{subject, "for the reviewer"}, [2]string{answer.Message.Subject, string(answer.Message.Data)})
				purged := requireAPIAnswer(t, c.Conn, "$JS.API.STREAM.PURGE."+native.RoleMailboxStream,
					[]byte(`{"filter":"`+subject+`","seq":`+strconv.FormatUint(sequence+1, 10)+`}`))
				require.True(t, succeeded(t, purged), "%s", purged.Data)
				require.Zero(t, streamMsgs(t, mail))
				requireRefusedPublish(t, c, bus.RoleMailboxHoldBarrier, "", []byte("a barrier"))
			})
			t.Run("budget", func(t *testing.T) {
				key := budgetKeys + "ses_a"
				storeOn(t, c.Conn, key, "full")
				read := requireAPIAnswer(t, c.Conn, "$JS.API.STREAM.MSG.GET."+budgets, []byte(`{"last_by_subj":"`+key+`"}`))
				require.Contains(t, string(read.Data), `"subject":"`+key+`"`)
				require.Equal(t, budgets, streamInfoName(t, requireAPIAnswer(t, c.Conn, "$JS.API.STREAM.INFO."+budgets, nil).Data))
				wide := connectStatic(t, r.s.url, probe)
				get, create := "$JS.API.DIRECT.GET."+budgets+"."+key, "$JS.API.CONSUMER.CREATE."+budgets+".layout"
				body := []byte(`{"stream_name":"` + budgets + `","config":{"name":"layout","ack_policy":"explicit"}}`)
				requireRefusedPublish(t, c, get, "", nil)
				requireRefusedPublish(t, c, create, "", body)
				requireNoRespondersTo(t, wide.Conn, get, nil)
				requireNoRespondersTo(t, wide.Conn, create, body)
				require.False(t, consumerExists(t, budget, "layout"))
			})
			t.Run("wake-key", func(t *testing.T) {
				requireRefusedPublish(t, c, wakeKeyGet, "", nil)
				requireRefusedPublish(t, c, "$JS.API.STREAM.MSG.GET."+fanoutStream, "", []byte(`{"last_by_subj":"`+fanoutKeys+native.WakeKeyKey+`"}`))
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
