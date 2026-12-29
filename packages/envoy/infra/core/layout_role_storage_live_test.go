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
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/topology"
)

// The role service's storage identity does its work across the accounts, as the auth service admits
// it at each step: it sits in the role account; its watch on the leases, a push consumer in the
// leases' account, gives it more values than fit without flow control and then a new one; it deletes one
// value of a lease by its number, which its grant refuses for a group's record; it puts a
// copy of role mail, reads it and purges it by its subject and sequence; it writes a group's record
// and reads it; it reads the suspend marks through their package, one and all of them; and the server
// tells it when its login ends. Its publish of that stream's barrier, a push to a session, a write and
// a direct get of a mark, a direct get of a session's projects in fan-out's state, and a direct get of a group's
// record and a consumer on that bucket are refused by its grant, and the last two also have no way
// out of the role account for a client there that may send any request.
func TestTheRoleServicesStorageWorksAcrossTheAccounts(t *testing.T) {
	t.Parallel()
	leases, mailbox := kvStream(bus.RoleLeasesBucket), topology.RoleMailStreamOf("ACME", "reviewer")
	leaseKeys, groupBuckets := "$KV."+bus.RoleLeasesBucket+".", []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket}
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			sides, added := storeSides(t, natsLayout(t, step), leases, mailbox.Name(), kvStream(bus.RoleGroupsBucket), kvStream(bus.RoleGroupsCopyBucket), fanoutStream, kvStream(native.MarksBucket))
			probe := fixture(reviewed.IdentityReadinessProbe, natslayout.RoleAccount)
			r := startStepRig(t, step, nil, "", append(added, probe)...)
			side := func(stream string) *natsgo.Conn {
				return static(t, r.s.url, sides[stream].name, sides[stream].seed).Conn
			}
			leaseSide := side(leases)
			createIn(t, leaseSide, leases, leaseKeys+">")
			mail := createIn(t, side(mailbox.Name()), mailbox.Name(), mailbox.Prefix()+">")
			groupStreams := map[string]jetstream.Stream{}
			for _, bucket := range groupBuckets {
				groupStreams[bucket] = createIn(t, side(kvStream(bucket)), kvStream(bucket), "$KV."+bucket+".>")
			}
			fanoutSide := side(fanoutStream)
			createIn(t, fanoutSide, fanoutStream, fanoutKeys+">")
			projects, err := native.ProjectsKey("owner", "ses_a")
			require.NoError(t, err)
			storeOn(t, fanoutSide, fanoutKeys+projects, "secret")
			markSide, markStream := side(kvStream(native.MarksBucket)), kvStream(native.MarksBucket)
			_, err = rigJetStream(t, markSide).CreateStream(rigContext(t), jetstream.StreamConfig{
				Name: markStream, Subjects: []string{"$KV." + native.MarksBucket + ".>"}, Storage: jetstream.MemoryStorage, AllowDirect: true,
				Metadata: map[string]string{bus.StreamIDMetadataKey: "the-store"},
			})
			require.NoError(t, err)
			mark, err := native.MarkKey("owner", "ses_a")
			require.NoError(t, err)
			standing, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: strings.Repeat("a", 32), At: time.Unix(1_798_000_000, 0).UTC(), Host: "host", Title: "agent"})
			require.NoError(t, err)
			storeOn(t, markSide, "$KV."+native.MarksBucket+"."+mark, string(standing))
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
			t.Run("a value of a lease", func(t *testing.T) {
				sequence := storeOn(t, leaseSide, leaseKeys+"ACME.deleted", "old")
				body := []byte(`{"seq":` + strconv.FormatUint(sequence, 10) + `,"no_erase":true}`)
				deleted := requireAPIAnswer(t, c.Conn, "$JS.API.STREAM.MSG.DELETE."+leases, body)
				require.True(t, succeeded(t, deleted), "%s", deleted.Data)
				for _, bucket := range groupBuckets {
					requireRefusedPublish(t, c, "$JS.API.STREAM.MSG.DELETE."+kvStream(bucket), "", body)
				}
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
			for _, bucket := range groupBuckets {
				t.Run(bucket, func(t *testing.T) {
					groups, key := kvStream(bucket), "$KV."+bucket+"."+bus.RoleGroupSmall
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
					require.False(t, consumerExists(t, groupStreams[bucket], "layout"))
				})
			}
			t.Run("marks", func(t *testing.T) {
				own, err := service(t, r.s.url, natsgrant.KindRoleStorage, "", "", natsgo.ReconnectBufSize(-1))
				require.NoError(t, err)
				store, err := markstore.New(own.Conn, "role_service", nil)
				require.NoError(t, err)
				reading, err := store.Read(rigContext(t), "owner", "ses_a")
				require.NoError(t, err)
				standing, _ := reading.Judge(marks.Owners{"owner": {}})
				require.Equal(t, marks.Stands, standing)
				all, err := store.Since(rigContext(t), markstore.Position{})
				require.NoError(t, err)
				require.True(t, all.IsWhole)
				require.Len(t, all.Entries, 1)
				key := "$KV." + native.MarksBucket + "." + mark
				requireRefusedPublish(t, c, key, "", []byte("ended"))
				requireRefusedPublish(t, c, "$JS.API.DIRECT.GET."+markStream+"."+key, "", nil)
			})
			t.Run("projects", func(t *testing.T) {
				requireRefusedPublish(t, c, fanoutStreamGet+"."+fanoutKeys+projects, "", nil)
				requireRefusedPublish(t, c, "$JS.API.STREAM.MSG.GET."+fanoutStream, "", []byte(`{"last_by_subj":"`+fanoutKeys+projects+`"}`))
			})
			t.Run("push", func(t *testing.T) {
				live, err := native.SessionLiveSubject("ses_a", strings.Repeat("c", 64))
				require.NoError(t, err)
				requireRefusedPublish(t, c, live, "", []byte("mail waits"))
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
