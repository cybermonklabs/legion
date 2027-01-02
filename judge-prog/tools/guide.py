import sys; sys.path.insert(0,'/legion/scratch/tmp/impl/judge-prog/tools')
from lib import *
P='docs/site/src/content/docs/broker/operate.md'
TEXT='''## A judge beside the broker

`envoy-login` is the login of the NATS hub in a program of its own. In this release it is a judge: it
sees each sign-in at the hub beside the broker, writes down what it would have answered, and answers
nobody. So a stack can see whether both decide alike before the program ever answers.

The judge lets nobody in, refuses nobody and stores nothing. You can start it and stop it at any moment.
It costs the broker one more question for each sign-in, and the login's database as many reads again. It
opens the connections of `BROKER_NATS_PATH_POOL_SIZE` and a few more for each copy.

### Before the judge starts

1. Give the hub the second queue (`loginJudge`), at each of its sets of servers. A session on the mail
   path `native` signs in at the new servers alone, so without the queue there the judge never sees it.
   Without it at today's servers the judge stays not ready and says so.
2. Name the judge's account in `BROKER_NATS_LOGIN_ACCOUNT` of the broker that it asks.
3. Give the login a database of its own (`BROKER_NATS_LOGIN_DATABASE_URL`), and let the broker start with
   it first. The broker makes the tables, and the judge waits for them.
4. Copy the database's id from the broker's log: the line `the NATS login's database` with `id`.

The judge has to run from the same release as the broker and with the same values of the settings that
both have. Otherwise the two differ for that reason alone.

### What the judge tells you

`GET /readyz` answers 200 while the judge sees the sign-ins at today's servers. Until then it answers 503
with one line that says what it waits for:

| It waits for | What to do |
| --- | --- |
| look 2: the login's database | The line says which of three it is. The judge's own database has another id than `ENVOY_LOGIN_DATABASE_ID`. Or the broker names another id. Or the broker names none yet, because it has not read it. A broker that is older than the route of the login, or that takes the judge for another account, is named too |
| look 3: the keys in the hub's file | One of the three seed files does not belong to the key in `ENVOY_LOGIN_HUB_KEYS`. The line names the file's setting |
| the keys of the platforms | An issuer of the services' tokens does not answer. The judge tries again every ten seconds |
| `the hub's file names no second queue` | Give the hub the queue. The judge asks again after the server has restarted |

The judge repeats both looks every ten seconds until they pass. `envoy_login_look_failed` is 1 for the
`look` that has not passed.

Once it is in the queue, its log says `the judge listens in the hub's second queue, and answers nobody`
with `servers`, once for each set of servers.

### Comparing the two

The judge and the broker each log one line for each sign-in, `natscallout: decided a sign-in`. Its member
`sign_in` has the same fields in both. `program` says who wrote it, and `connection` is the same in both
lines about one sign-in. Put the two lines with one `connection` side by side. `at_ms` and `took_ms` may
differ. Everything else has to be equal.

A single difference can be no fault. Both programs get the question at the same moment. If the session's
path, its list of projects or an end changes just then, each can be right. Such a difference does not
come again at the session's next sign-in. One that comes again is real.

Stop the judge once it has seen every kind of service and a session on each path that the stack uses, and
no difference came again. Scale it to zero. Nothing else has to change.

### Alerts while it runs

The judge counts in the broker's series `broker_nats_callout_...`, since the same code counts. Its
`broker_nats_callout_login_level` is always -1. So select the broker's job in each alert on these
series: a judge that fails keeps nobody out.

The judge's read `token` in `broker_nats_callout_reads_total` is its question to the broker. It fails also
while the broker or the broker's database is away.

### The settings that it shares with the broker

These have the names and the values that they have at the broker, and the same code reads them.

| Setting | What the program needs it for |
| --- | --- |
| `BROKER_NATS_URLS`, `BROKER_NATIVE_NATS_URLS` | Today's servers, and the new ones. The program does not start without the first |
| `BROKER_NATS_SEED_FILE`, `BROKER_NATS_ISSUER_SEED_FILE`, `BROKER_NATS_XKEY_SEED_FILE` | The three keys of the login, as files |
| `BROKER_NATS_SERVICES` | Who gets in as which service. Give the whole list, with the edge listeners |
| `BROKER_NATS_LEGION_PROJECTS`, `BROKER_NATS_LISTENER_MACHINE_IDS` | The rights that must not reach into another program's mail |
| `BROKER_NATS_WAKE_READERS` | The readers that a `wake-advisories` service watches. Needed where the list of services has such an entry |
| `BROKER_NATS_K8S_AUDIENCE`, `BROKER_NATS_GOOGLE_AUDIENCE`, `BROKER_K8S_OIDC_ISSUER`, `BROKER_K8S_OIDC_AUDIENCE`, `BROKER_GOOGLE_OIDC_ISSUER` | The check of a service's own token |
| `BROKER_EXCHANGE_ACCOUNTS`, `BROKER_EXCHANGE_JOB_ACCOUNTS`, `BROKER_EXCHANGE_K8S_AUDIENCE`, `BROKER_EXCHANGE_K8S_ISSUER`, `BROKER_VM_EXCHANGE_ACCOUNTS`, `BROKER_VM_EXCHANGE_JOB_ACCOUNTS`, `BROKER_VM_SERVICES` | The projects of a Legion daemon whose entry in the list of services has `-` and not `*`. Without the list that names it, the program refuses a daemon that the broker lets in |
| `BROKER_GOOGLE_OIDC_AUDIENCE` | Needed with the two `BROKER_VM_EXCHANGE_...` settings. The broker does not start with it while nobody signs in to its API by a Google account. The program takes it and does nothing with it |
| `BROKER_NATS_ACCOUNT`, `BROKER_NATS_CLICKHOUSE_ISSUER`, `BROKER_NATS_STREAMS_OPERATOR_MADE` | As at the broker |
| `BROKER_NATS_LOGIN_DATABASE_URL`, `BROKER_NATS_PATH_POOL_SIZE` | The login's database. The program does not start without the first |
| `BROKER_NATS_SESSION_PROFILES`, `BROKER_NATS_NATIVE_SESSIONS`, `BROKER_NATS_NEW_SESSION_PATH`, `BROKER_NATS_NATIVE_INSTALL`, `BROKER_NATS_PATHS_LET_IN` | Which session gets which mail path, and who gets in at today's servers |
| `BROKER_NATS_SERVER_NAMES`, `BROKER_NATIVE_NATS_SERVER_NAMES` | With these the program reads which pods and accounts have ended. A judge cuts no connection |
| `NATS_SERVICE_TOKEN_FILE` | The file with the program's own token for the hub. Needed with `BROKER_NATS_SERVER_NAMES`. Its path may differ from the broker's |
| `BROKER_NATS_HOLD_READ` | Nothing. The program does not start where it is `true`: it does not know whom the broker holds, and would let in writers that the broker keeps out |
| `BROKER_EXCHANGE_RESULT_WORKFLOWS` | Nothing. The broker does not start with it while `BROKER_PROFILES_FILE` is not set. The program does not ask for that file, and takes the setting as it is |
| `BROKER_EXCHANGE_READ_ACCOUNTS`, `BROKER_EXCHANGE_ISSUE_CREATE_PODS`, `BROKER_POD_REGISTRATION_AUDIENCE`, `BROKER_EXCHANGE_GITHUB_ISSUER`, `BROKER_EXCHANGE_GITHUB_AUDIENCE`, `BROKER_EXCHANGE_WORKFLOWS`, `BROKER_EXCHANGE_JOB_WORKFLOWS`, `BROKER_EXCHANGE_DEPLOY_WORKFLOWS`, `BROKER_SIGNIN_DEVICE_AUDIENCE`, `BROKER_VM_PROJECTS`, `BROKER_VM_INSTANCES`, `BROKER_OIDC_ISSUERS`, `BROKER_OIDC_ACCOUNTS` | Nothing. The shared code reads and checks them with the ones above, so they may stand there and may be left out |

### The settings of the program alone

| Setting | What it says |
| --- | --- |
| `ENVOY_LOGIN_MODE` | `judge`. This release has no other, and there is no default |
| `ENVOY_LOGIN_CIPHER_URL` | The address of the broker, which the program asks about each session's token |
| `ENVOY_LOGIN_CIPHER_TOKEN_FILE` | The file with the program's own token for the broker. Its audience is one of the broker's `BROKER_K8S_OIDC_AUDIENCE` |
| `ENVOY_LOGIN_DATABASE_ID` | The id that the login's database has to have, as the broker logs it |
| `ENVOY_LOGIN_HUB_KEYS` | The public keys of the login in the hub's file, `user=U...,issuer=A...,xkey=X...`. Take them from that file and not from the seeds: look 3 compares the two |
| `ENVOY_LOGIN_METRICS_LISTEN_ADDR` | Where `/metrics`, `/livez` and `/readyz` are. The default is `127.0.0.1:13392`, which reaches nobody outside the pod. In a pod set `0.0.0.0:13392` |

**Not for the program:** `BROKER_EXCHANGE_INTROSPECTORS`, `BROKER_NATS_LOGIN_ACCOUNT`,
`BROKER_NATS_HOLD_SIGNING_KEYS`, `BROKER_NATS_HOLD_POOL_SIZE` and `BROKER_NATS_HOLD_READERS`. They are the
broker's own, and the program does not read them.

'''
def guide():
    s=open('/legion/scratch/tmp/impl/judge-prog/base/'+P).read() if os.path.exists(R+'base/'+P) else take(P)
    for a,b in (('## After a restore of the broker\'s database\n',TEXT+'## After a restore of the broker\'s database\n'),
      ('This release has no such program yet.\n','`envoy-login` is such a program ([A judge beside the broker](#a-judge-beside-the-broker)).\n')):
        assert s.count(a)==1,a; s=s.replace(a,b)
    put(P,s)
guide()
