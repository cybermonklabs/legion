package config

import (
	"bytes"
	"cmp"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/appops"
	"github.com/sjawhar/envoy/internal/cipher/approval"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/leasetime"
	"github.com/sjawhar/envoy/internal/cipher/netaddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/rulehost"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolefront"
)

type Config struct {
	PolicyConfiguration policy.Configuration
	// BROKER_REQUESTER_PLACEMENTS: the role of each box and pod that a person's sessions run on,
	// whitespace-separated <role>=box=<account> and <role>=pod=<issuer>=<subject> entries. The
	// account is the Google service account of the box that the person signed in on. The issuer
	// and the subject are those of the pod's Kubernetes service account token. For example:
	// engineering=box=example-box@example-project.iam.gserviceaccount.com
	// engineering=pod=https://cluster.example.com/oidc=system:serviceaccount:example-ns:example-session
	//
	// A secret whose source is tagged requester-role is served only to a person's session on a box
	// or pod with that role; every other request for it is refused, whomever else its policy
	// admits. A role can stand in several entries.
	//
	// Unset or blank, no box or pod has a role, so every request for a secret with that tag is
	// refused. The broker refuses to start on an entry of neither form; a role that is not 1 to 64
	// lowercase letters, digits and hyphens, or that starts or ends with a hyphen; an account that
	// is no user-managed Google service account, or is a project's default one; an issuer that is
	// no http or https URL, or that holds a user name, a password, a query or a fragment; a subject
	// that is no Kubernetes service account's; and an account, or an issuer and subject, that two
	// entries name.
	BoxRequesterRoles map[identity.Account]string
	PodRequesterRoles map[[2]string]string
	// BROKER_LISTEN_ADDR: the host:port the broker listens on.
	ListenAddr string
	// BROKER_METRICS_LISTEN_ADDR: the address the broker's metrics port binds, default
	// 127.0.0.1:13382, which answers GET /metrics in the Prometheus text format and the NATS auth
	// service's liveness at GET /livez (natscallout.Livez), and nothing else.
	// It is a port of its own rather than a route of the API's, so that who may scrape a pod is
	// the deployment's to decide apart from who may call the broker: the API's address is the one
	// the load balancer sends every caller to. It is a third port of the same process, bound and
	// drained with the API's, and a pod that cannot bind it refuses to start.
	MetricsListenAddr string
	// BROKER_DATABASE_URL: the Postgres connection URL, the one variable that says which database
	// the broker uses and how it signs in. Required. The broker applies its own migrations at
	// startup. A URL that names a user and no password (neither in the URL nor from PGPASSWORD or a
	// passfile) and whose host is an Amazon RDS endpoint (one ending in .rds.amazonaws.com) signs in
	// by RDS IAM authentication: each new connection signs in with an auth token the broker mints
	// for that user and host from the AWS SDK's default credentials, in the region AWS_REGION,
	// AWS_DEFAULT_REGION or the shared AWS config names, which need rds-db:connect on the database
	// user. Such a URL must name that one host, with sslmode=verify-full and an sslrootcert file (the
	// broker image ships the RDS CA bundle at /etc/ssl/rds/global-bundle.pem), or the broker refuses
	// to start, since a token is a password to the database for 15 minutes; sslrootcert=system is
	// refused too, since the system trust store holds no RDS CA. Any other URL, one carrying its own
	// password or a passwordless one to a local Postgres that trusts its clients, connects as given.
	// Nothing is substituted into it: a URL naming the removed ${BROKER_DATABASE_PASSWORD}
	// placeholder is refused, as BROKER_DATABASE_PASSWORD itself is. A URL holding an "@" after its
	// user name and password is refused by the store, naming this variable alone (store.Open).
	DatabaseURL string
	DatabaseIAM bool
	// BROKER_PUBLIC_URL: the broker's own address as its callers reach it, an absolute http or
	// https URL with no path. Required. Every signed proof and request object names it, so a client's
	// AGENT_SECRETS_URL must be exactly this.
	PublicURL string
	// BROKER_MACHINE_LOGIN_URL: the absolute http(s) URL of the page where a person types a
	// machine login's code (Dispatch's /credentials/machine). Optional. The device grant's
	// verification_uri names it, so a machine shows its person where to go, and with no page to
	// show there is no device grant: the broker composes none of its handlers, POST
	// /v1/oauth/device_authorization is not mounted at all (404), and the authorization server
	// metadata leaves the device code out of grant_types_supported. Everything else the OAuth
	// provider serves — the token endpoint, the RFC 8693 exchange, introspection and revocation
	// — is served either way. Unset is the deployment where machines hold a cloud identity and
	// no person ever types a code.
	MachineLoginURL string
	// BROKER_DISPATCH_SIGNIN: on, or unset or blank for off; any other value refuses the start.
	// On, a device login may name the OAuth scope dispatch: a Dispatch sign-in, which its person
	// approves with the Dispatch scopes they tick and which enrolls no session and reads no
	// secret, and the metadata's scopes_supported names dispatch. Off, every step of a Dispatch
	// sign-in is refused DISPATCH_SIGNIN_OFF: its device authorization, its approval, its device
	// code grant, its refresh and its trade, so turning it off stops every sign-in until it is
	// turned on again; a denial is still decided, and a machine login and every other route are
	// unchanged. Needs BROKER_MACHINE_LOGIN_URL, since a Dispatch sign-in is a device login. Turn
	// it on only once every broker replica runs a build that reads this setting: an older replica
	// would decide and trade a Dispatch sign-in as a machine login. Its rollback is four steps:
	// unset it on every replica and let that roll finish; let the sign-ins still pending expire
	// (their PendingTTL); run `envoy-broker revoke-dispatch-signins`, with which the broker itself
	// revokes every credential whose dispatch_scopes is not null (enroll.Service.RevokeDispatchSignIns,
	// ending its tokens), reading no setting but BROKER_DATABASE_URL (LoadDatabase); then roll back.
	DispatchSignIn bool
	// BROKER_EDGE_LISTEN_ADDR: the host:port the broker's edge binds, a fourth port of the same
	// process, bound and drained with the API's. Its port is a decimal number, and it is refused
	// when that number is the port of BROKER_LISTEN_ADDR, BROKER_METRICS_LISTEN_ADDR,
	// BROKER_AIRLOCK_LISTEN_ADDR or BROKER_AIRLOCK_TLS_LISTEN_ADDR, each read as the bind reads it,
	// so 013382 is 13382. The edge is
	// what a caller outside the deployment's private network reaches through a public load
	// balancer, and it serves three routes and no other: POST /v1/oauth/device_authorization,
	// POST /v1/oauth/token and GET /healthz; any other method on the two login paths is 405. On
	// the two login routes a caller's address is the second-to-last X-Forwarded-For entry, the
	// one the load balancer appends for the client it accepted (a login request with fewer than
	// two is 400 REQUEST_INVALID); the edge's buckets are its own, so a flood there spends
	// nothing a caller of BROKER_LISTEN_ADDR is held to; a machine login naming an address on
	// BROKER_SIGNIN_DOMAIN or a BROKER_SIGNIN_WORKSPACE_DOMAINS domain is 400
	// EDGE_WORKSPACE_LOGIN before any of them is spent; and the token route takes the device
	// code, the refresh token and the trade of the broker's own access token, and answers every
	// other grant 400 unsupported_grant_type. Set together with BROKER_EDGE_URL and
	// BROKER_EDGE_MACHINE_LOGIN_URL, or none of the three: unset, the broker has no edge and binds
	// nothing for one. Needs BROKER_MACHINE_LOGIN_URL, since the device grant is what the edge
	// serves, and BROKER_SIGNIN_DOMAIN, the Workspace it refuses.
	EdgeListenAddr string
	// BROKER_EDGE_URL: the broker's own address as a caller of its edge reaches it, an absolute
	// http or https URL with no path, whose origin is not BROKER_PUBLIC_URL's: the two are
	// compared as a DPoP proof's htu is, the scheme and the host without regard to case and the
	// scheme's default port the same as none, so https://secrets.example:443 is refused beside
	// https://secrets.example. A machine login's request object made at the edge names it as its
	// audience and every DPoP proof sent there names it and the route's path, as one made on
	// BROKER_PUBLIC_URL names that, so neither is spendable at the other. Set with
	// BROKER_EDGE_LISTEN_ADDR. cmd/cipherd refuses an http one unless the store is a development
	// store (BROKER_SECRETS_STORE=memory).
	EdgeURL string
	// BROKER_EDGE_MACHINE_LOGIN_URL: the absolute http(s) URL of the page a person decides a
	// machine login made at the edge on, which that login's verification_uri names in place of
	// BROKER_MACHINE_LOGIN_URL. Set with BROKER_EDGE_LISTEN_ADDR. cmd/cipherd refuses an http one
	// unless the store is a development store, as it does BROKER_EDGE_URL.
	EdgeMachineLoginURL string
	// BROKER_API_ACCOUNTS: the accounts that call the broker's named-caller routes — the approval
	// routes Dispatch's server calls on a person's behalf, the introspection route a resource server
	// reads one of the broker's access tokens back through, the grant-log route a quarterly access
	// review reads the broker's audit trail through, the GitHub App operations route, and the group
	// members route a sync tells the broker every group's members through —
	// whitespace-separated <caller>=<account> entries.
	// An account is a Kubernetes service account, written as the subject a projected token carries
	// and, where the entry names the issuers its token is taken from, =<issuer name>[,<issuer
	// name>…] after it (dispatch=system:serviceaccount:example-ns:example-dispatch=first), or a
	// Google service account, written as google: and the account's address
	// (listener=google:example-listener@example-project.iam.gserviceaccount.com). The two kinds are
	// told apart by the entry's own text and never by guessing at its shape: a Kubernetes subject
	// names its kind already, and the google: tag names the other, so a mistyped address is refused as
	// the kind it was written as rather than read as the other. A Kubernetes caller presents its own
	// projected token, of an audience BROKER_K8S_OIDC_AUDIENCE lists, verified against the issuer of
	// BROKER_K8S_OIDC_ISSUER that the token names, as every other ServiceAccount token the broker
	// takes is, and is looked up by the token's sub; so a Kubernetes entry needs that pair. Its token
	// is taken only from the issuers its entry names, by their names in BROKER_K8S_OIDC_ISSUER, and
	// an entry that names none takes the first issuer of that list alone, so an entry written for one
	// cluster keeps its meaning while that cluster stays first in the list; a listed account's token
	// from another issuer is 403 ACCOUNT_NOT_LISTED, as an account no entry lists is. An entry naming
	// an issuer the list does not hold or naming one twice, any issuer name while
	// BROKER_K8S_OIDC_ISSUER is one bare URL or unset, and an issuer name on a google: entry refuse
	// the boot. A Google caller presents its
	// machine's own Google identity token, for BROKER_GOOGLE_OIDC_AUDIENCE — the audience every
	// machine of the deployment already holds one for — verified against BROKER_GOOGLE_OIDC_ISSUER,
	// and is looked up by the token's email; so a Google entry needs BROKER_GOOGLE_OIDC_AUDIENCE.
	// Either token is refused if it lives longer than an hour from its issue, as a service's login
	// token is. A project's default Google accounts and Google-managed service agents are refused here
	// as they are in BROKER_VM_SERVICES, since a token from one proves nothing about which machine is
	// asking. The caller's name decides what the account may do, and the broker knows six: dispatch
	// reaches every one of those routes but the grant log and the group members route, the ten
	// Dispatch's server relays a person's decisions and reads through as well as introspection and
	// every App operation;
	// listener reaches introspection alone, since the Envoy listener reads a token back and relays
	// no decision, and may say there which session it is about to serve; token-reader reaches
	// introspection alone too, for every other service that reads a token back; access-review reaches
	// GET /v1/grant-log alone, which answers every audit row of a closed period, so whoever runs the
	// quarterly review reads the whole trail and can decide nothing, release no secret value and write
	// no row; legion-daemond, the Legion daemons'
	// service, reaches the App operations that read the App and its installations alone
	// (BROKER_GITHUB_APP_OPERATIONS binds it to its App); and group-sync, the sync that tells the
	// broker every group's members, reaches PUT /v1/groups alone, where it replaces the set the
	// broker keeps in its store (no admission check reads that set yet; BROKER_DIRECTORY_ACCOUNT's
	// reader still decides who is a member). Dispatch's server is deliberately not
	// given the grant log: it already holds approval authority over every person's secrets, and the
	// review is a reader, so the two stay
	// separate names and separate accounts. A name the broker does not know refuses the boot naming
	// it and the names it knows, so a typo never quietly produces a caller that reaches nothing, and
	// a new caller is a deliberate edit to the broker's own table (api.AccountFor). A listed caller
	// reaching a route its name does not carry is 403 ACCOUNT_LACKS_POWER, which is a different fact
	// from an account that is not listed at all (403 ACCOUNT_NOT_LISTED). A namespace's default
	// account is refused, as is an account given twice, since each account names one caller; one
	// caller may be named for several accounts, as each project's daemon is. APIAccounts is keyed by
	// account, each answering its caller, that caller's powers and, for a Kubernetes caller, the
	// names of its issuers. Unset, no caller reaches those routes.
	APIAccounts map[identity.Account]api.Account
	// BROKER_ROLE_FRONT, BROKER_ROLE_GROUP, BROKER_ROLE_PRINCIPAL_PREFIX,
	// BROKER_ROLE_FRONT_FAMILIES: the Envoy and Open Policy Agent front before the broker. The
	// front verifies each caller's identity token, removes every copy of the
	// X-Theorem-Roles, X-Theorem-Principal, X-Theorem-Subject-Roles and X-Theorem-Subject-Principal
	// headers the client sent, and sets X-Theorem-Roles to the addresses of the front's groups that
	// hold the caller, separated by commas, and X-Theorem-Principal to the caller's principal, one
	// lowercase <name>@<project>.iam.gserviceaccount.com address. On the routes whose body carries
	// the token a decision judges (POST /v1/oauth/token, POST /v1/launcher-credentials/token, POST
	// /v1/enrollments and POST /v1/oauth/exchange/pod-sessions) it verifies that token too and sets
	// the two subject headers to its groups and principal in the same forms. BROKER_ROLE_FRONT is
	// off, the default when unset, or enforce; BROKER_ROLE_GROUP is the address of a role's group
	// with {role} where the role goes, such as access-broker-{role}@example.com, one lowercase
	// address with {role} once before the @, required under enforce. BROKER_ROLE_PRINCIPAL_PREFIX
	// is the lowercase start of every workload principal's name (the deployment's, such as wp-),
	// required under enforce: a pod's session name is the rest of its principal's name, and a
	// principal outside the prefix keeps its whole local part. Off, the broker reads none of those
	// headers, and a copy a client sends changes nothing.
	//
	// Under enforce the headers decide what the account lists decide while it is off, one family
	// of decisions at a time: BROKER_ROLE_FRONT_FAMILIES names the families the headers decide,
	// separated by commas, of powers, registrars, services, exchange and vm, the five items below
	// in order (services covers a service's token login, its service routes and a pod's
	// enrollment). Unset, it is every family. A family it leaves out keeps its list's decision and
	// reads no header, as while BROKER_ROLE_FRONT is off. An unknown or repeated name refuses the
	// boot naming the setting, so a misspelt family never stays on its list unseen. It is read only
	// under enforce, and it is temporary: the change that removes the last family's list removes it
	// and every list decision with it. Under enforce, BROKER_POD_OPERATORS with services on,
	// BROKER_PANE_REGISTRARS or BROKER_OIDC_ACCOUNTS with exchange on, and
	// BROKER_VM_EXCHANGE_ACCOUNTS or BROKER_VM_EXCHANGE_JOB_ACCOUNTS with vm on, refuse the boot:
	// each would still admit beyond the roles (refuseListsBesideTheRoles).
	//
	//   - The powers of a caller of the routes BROKER_API_ACCOUNTS gives powers, from its own
	//     X-Theorem-Roles: introspect (reading a token back), session-serve (the listener's word
	//     that it is about to serve a session), decision-relay (relaying a person's decisions and
	//     ending a broker token), grant-log (GET /v1/grant-log), group-set (PUT /v1/groups),
	//     github-app (every App operation, under the dispatch binding of
	//     BROKER_GITHUB_APP_OPERATIONS) and github-app-read (the four reads of the App, under the
	//     legion-daemond binding). A request to one of those routes that carries no such header,
	//     carries it twice or names an entry that is no address is 403 ROLE_HEADER_REFUSED, and a
	//     caller in none of the groups a route needs is 403 ROLE_REQUIRED, naming them.
	//   - Who may register a pod's session name (POST /v1/oauth/exchange/pod-sessions): a caller
	//     whose X-Theorem-Roles names pod-register, in place of BROKER_POD_REGISTRARS' registrars;
	//     the pod's subject roles must name exactly one exchange-<project> role, which the
	//     registrar's roles name too, and none of read-only, jobs-<project> and pod-register, whose
	//     pods' sessions are fixed (409 SESSION_FIXED). The pairs of BROKER_POD_REGISTRARS and
	//     BROKER_POD_ENROLLMENT_REGISTRARS still hold each registrar to the accounts they name.
	//   - The service of a service's token login and of its service routes: the one
	//     service-<name> role of the token's roles, in place of BROKER_SERVICE_LOGINS; none or two
	//     are refused.
	//   - A Kubernetes pod's token exchange, from the subject headers, in place of
	//     BROKER_EXCHANGE_ACCOUNTS, BROKER_EXCHANGE_READ_ACCOUNTS, BROKER_EXCHANGE_JOB_ACCOUNTS and
	//     BROKER_EXCHANGE_ISSUE_CREATE_PODS, which the trade does not read (a pod's enrollment and
	//     requests read its entry's projects only as far as its roles covered them, and a daemon's
	//     delegation reads its entry only to refuse): read-only gives a token that reads as the
	//     pod's one service-<name> role; jobs-<project> (jobs-public for the public projects) a
	//     job's token over those projects; exchange-<project> a token acting for the owner Dispatch
	//     names of that project, refused while Dispatch cannot say; issue-create beside
	//     exchange-<project> alone, not beside pod-register, lets the token create issues. Roles of two of those kinds,
	//     or two exchange-<project> roles, are refused, and so is a pod with none unless it is a
	//     person's pod, which the roster decides. The token's issuer is the issuer whose keys
	//     verified it, any issuer of BROKER_K8S_OIDC_ISSUER. The session name comes from
	//     X-Theorem-Subject-Principal: the rest of its name after BROKER_ROLE_PRINCIPAL_PREFIX, or
	//     its whole local part outside that prefix, is the one session of a read-only or
	//     jobs-<project> pod, which needs no registration. A pod whose roles name pod-register beside
	//     one exchange-<project> role is that project's Legion daemon, whose one session is
	//     legion-daemon:<PROJECT>, and whose token carries the legion-status right. Any other
	//     exchange-<project> pod trades under the session it names, held to its pod's
	//     registration. A missing, repeated or malformed principal is refused.
	//   - A pod's enrollment (POST /v1/enrollments) is held to its subject roles beside the lists,
	//     which still stand: the pod's one service-<name> role must be the service BROKER_SERVICES
	//     binds its account to, and its exchange-<project> and jobs-<project> roles must cover the
	//     projects the exchange's entry maps its account to; an entry's person must be the owner
	//     Dispatch names of the entry's project.
	//   - A VM's token exchange is held to its subject service-<name> role beside its
	//     BROKER_VM_SERVICES entry, which must name the same service, and a VM entry that gives a
	//     person or a job's projects is refused.
	//
	// Under enforce, whatever the families, a Google-issued credential the broker verifies itself
	// (a VM's or a signing-in machine's token at the exchange, a person's sign-in token there, and
	// an API or NATS caller's Google identity token) whose account is a workload principal, a
	// service account whose name begins with BROKER_ROLE_PRINCIPAL_PREFIX, is refused: such a
	// principal acts only through the front's mapping of its projected Kubernetes token.
	//
	// The broker never falls back to a list. BROKER_API_ACCOUNTS, BROKER_POD_REGISTRARS,
	// BROKER_SERVICE_LOGINS and the exchange lists are still read under enforce and refuse the boot
	// as they do while it is off; BROKER_GITHUB_APP_REPOSITORIES still narrows the App operations
	// of an account it names. The routes a person's sign-in, a session's or a machine credential's
	// proof or the NATS settings authenticate read no header. A value of BROKER_ROLE_FRONT other
	// than off or enforce, a BROKER_ROLE_GROUP or BROKER_ROLE_PRINCIPAL_PREFIX of another form,
	// and either unset under enforce, refuse the boot naming the setting. Group addresses and the
	// principal prefix are the deployment's, so the broker holds none of its own.
	RoleFront identity.RoleFront
	// BROKER_EXCHANGE_INTROSPECTORS: the listed callers (BROKER_API_ACCOUNTS) that alone read back
	// the tokens an exchange entry mints, as whitespace-separated
	// <account>=<API account>[,<API account>…] entries, each account written as
	// BROKER_API_ACCOUNTS writes one: first the account of a BROKER_EXCHANGE_ACCOUNTS,
	// BROKER_EXCHANGE_READ_ACCOUNTS, BROKER_EXCHANGE_JOB_ACCOUNTS, BROKER_VM_EXCHANGE_ACCOUNTS or
	// BROKER_VM_EXCHANGE_JOB_ACCOUNTS entry, then the listed accounts that may read its tokens back
	// (system:serviceaccount:example-ns:worker=system:serviceaccount:example-ns:dispatch,
	// system:serviceaccount:example-ns:listener with no space after the comma).
	// A token the exchange mints for a bound entry records those accounts, and POST
	// /v1/oauth/introspect answers it live to them alone: to every other listed caller it is
	// {"active":false}, as a token the broker never issued is, and the broker logs that answer
	// at WARN naming the caller's account, the accounts the token is bound to and its session,
	// never the token. So two Dispatches that share one broker each read back their own
	// deployment's tokens and not the other's, which nothing in a token names otherwise: its holder
	// signs the URL its DPoP proof names. List every resource server that reads the entry's
	// tokens, since a Dispatch and the Envoy listener its sessions call each introspect them. Among
	// those accounts the word nats names the NATS auth service of the broker's hub
	// (NATSAuthReaderWord), whichever copy runs it, so a copy without BROKER_NATS_URLS takes the word
	// too. That service introspects a session's token as the reader NATSAuthReader: a token whose entry
	// binds it to accounts that leave nats out is refused at the hub, as it is answered not live to a
	// listed caller its entry does not name, and the refusal is logged the same way. An entry the
	// setting names no account for mints tokens every listed caller and the auth service read back, as
	// before the setting, and a workflow's token, a person's sign-in and a machine login's own
	// token are bound to no account. A token records its binding when it is minted, so a change
	// reaches the tokens minted after it, every earlier one ending within
	// BROKER_ACCESS_TOKEN_SECONDS, and a broker of a build older than this setting neither records
	// nor checks one: the binding holds once every replica runs this build. The boot refuses,
	// naming the entry: an entry of another form; an account no exchange entry lists; an API account
	// BROKER_API_ACCOUNTS does not list, or lists under a name that reads no token back
	// (access-review); an account bound twice; and an API account, or nats, named twice for one
	// account.
	// Introspectors is keyed by the account whose tokens it binds, each answering the listed
	// accounts that read them back, in the order given. Unset, no token is bound.
	Introspectors map[identity.Account][]identity.Account
	// BROKER_SIGNIN_ISSUER, BROKER_SIGNIN_CLIENT_ID, BROKER_SIGNIN_CLIENT_SECRET_FILE,
	// BROKER_SIGNIN_DOMAIN, BROKER_SIGNIN_SESSION_SECONDS: the broker's own OpenID Connect client,
	// through which a person signs in to the broker's approval page to approve a secret request:
	// the provider's issuer (an absolute https URL, or http only to a loopback host, for a run on
	// one machine), the client's id, a file holding the client's secret (read at startup and
	// trimmed; no variable carries the secret itself, so BROKER_SIGNIN_CLIENT_SECRET is refused),
	// the Google Workspace domain a person's ID token must name in its hd claim (this domain is
	// the gate, whatever audience the one consent screen both Google clients share is set to), and
	// how many seconds a sign-in lasts (an absolute expiry nothing extends, at most 86400, 24
	// hours, the default). The first four are required unless BROKER_SIGNIN is off: a broker that
	// signs people in and is missing any of them refuses to start, naming the ones missing, since
	// nobody could approve a secret request on a page nobody can sign in to. With BROKER_SIGNIN
	// off every one of the five is refused, and SignIn is empty.
	SignIn approval.SignIn
	// BROKER_SIGNIN_WORKSPACE_DOMAINS: the other domains the Google Workspace owns beside
	// BROKER_SIGNIN_DOMAIN, separated by commas, each a lowercase domain name; an
	// internationalized one is written in Unicode or as its A-labels, and is held as its A-labels.
	// The broker's edge (BROKER_EDGE_LISTEN_ADDR) refuses a machine login naming an address on any
	// of them or on a subdomain of one, as it refuses one on BROKER_SIGNIN_DOMAIN, and serves no
	// token of a machine login whose person is on one, so nobody on the internet can name or use a
	// person of the Workspace there. projectaccess.Members takes a person for a colleague by an address
	// on one of these domains, as on BROKER_SIGNIN_DOMAIN, where Dispatch names no kind for them. Unset, the
	// Workspace is BROKER_SIGNIN_DOMAIN alone. An empty entry, or one that is no lowercase domain name, refuses
	// the start naming its position, and BROKER_SIGNIN=off refuses it, since that broker names no
	// Workspace.
	SignInWorkspaceDomains []string
	// BROKER_SECRETS_STORE: which secret store the agent secrets live in, by its name in the store
	// registry (internal/cipher/secretstore/backends): aws-secrets-manager (the default when unset,
	// AWS Secrets Manager with the agent-secrets key in AWS KMS), gcp-secret-manager (Google Cloud
	// Secret Manager with the agent-secrets key in Cloud KMS, read under Application Default
	// Credentials: on GKE, Workload Identity for the broker's ServiceAccount, with no key file), or
	// memory (the development store, for local runs and tests alone: the JSON file
	// BROKER_MEMORY_SECRETS_FILE names). It decides BROKER_SECRETS_PREFIX's form and which of the
	// stores' own variables is required; a variable of another store is refused.
	Secrets secretstore.Config
	// BROKER_PROFILES_FILE: the path of the profiles file, profiles.json, whose kinds say which
	// hosts a credential of each kind may reach and in which headers, and which names each
	// profile a caller asks for: its source secret and its scope. The broker reads it once at
	// start, so a change to it rolls the pods; it refuses to start on a file it cannot read,
	// cannot parse, or whose kinds or profiles it refuses, naming the file, the kind or profile
	// and the field. A secret whose proxy tag names a kind of the file is never released as a
	// value: a session is given a placeholder, and the broker swaps the real value into the
	// headers the kind names. Empty (the default) is a deployment with no kinds, no profiles and
	// no proxy, where every granted secret is released as its value.
	ProfilesFile string
	// BROKER_AIRLOCK_LISTEN_ADDR: the address the airlock's proxy port binds, default
	// 127.0.0.1:13381. It is a second port of the same process, so it is bound and drained with
	// the API's. Bound only when BROKER_PROFILES_FILE declares a kind or holds a dpop block; a
	// deployment with neither, or with no profiles file, binds no proxy port.
	AirlockListenAddr string
	// BROKER_AIRLOCK_TLS_LISTEN_ADDR, BROKER_AIRLOCK_TLS_CERT_FILE, BROKER_AIRLOCK_TLS_KEY_FILE: a
	// second airlock port that takes proxy requests inside TLS, with the PEM certificate and key it
	// presents. An Agent Substrate actor's egress gateway passes our services only as TLS with a
	// matching server name, so an actor reaches the airlock only here. This port carries only hosts
	// a grant binds: the actor's egress policy stays its only allowlist. All three are set
	// together, and only where BROKER_PROFILES_FILE gives the airlock a proxy port; unset, no
	// second port is bound.
	AirlockTLSListenAddr string
	AirlockTLSCertFile   string
	AirlockTLSKeyFile    string
	// BROKER_AIRLOCK_PROXY_URL: the URL a command reaches the airlock's proxy port at, which
	// every release of a name behind the airlock carries, so the command points its HTTPS_PROXY
	// at it. Required when BROKER_PROFILES_FILE declares a kind or holds a dpop block. With
	// BROKER_PROFILES_FILE set, a value given is refused at start unless it is an absolute http or
	// https URL with a host: a value with no scheme or no host would boot and then fail every
	// airlock run one command at a time. It is a setting of its own rather than BROKER_PUBLIC_URL
	// with another port, because the Service port a pod dials need not be the container port the
	// broker binds.
	AirlockProxyURL string
	// BROKER_AIRLOCK_CA_CERT_FILE: the PEM certificates of the proxy's certificate authority for
	// a deployment without Certificate Authority Service: an intermediate and then each authority
	// up to and including its root, or a self-signed root alone. Required when
	// BROKER_PROFILES_FILE declares a kind or holds a dpop block and BROKER_PROXY_CA_POOL is unset,
	// and then read once at start as half of that authority, with BROKER_AIRLOCK_CA_KEY_FILE; a
	// pair the authority refuses refuses the start, as does a chain that does not reach its root or
	// that would sign no trusted leaf for a bound host. With BROKER_PROXY_CA_POOL set it is not
	// read. A deployment with no kind and no dpop block reads neither file. What a release carries
	// is the root of the chain rather than this file's bytes, so a file that holds more than the
	// certificates hands a command nothing more. Both broker pods mount the same file from one
	// Kubernetes Secret, so a command's trust does not depend on which pod released its values.
	AirlockCACertFile string
	// BROKER_AIRLOCK_CA_KEY_FILE: the PEM private key of the first certificate of
	// BROKER_AIRLOCK_CA_CERT_FILE, which the proxy port signs each host's certificate with.
	// Required with that file, and mounted from the same Kubernetes Secret, which no container but
	// the broker's mounts: it is the key that lets its holder be any host a command trusts.
	AirlockCAKeyFile string
	// BROKER_PROXY_CA_POOL: the pool of Certificate Authority Service each broker pod asks for
	// its own intermediate, projects/<project>/locations/<location>/caPools/<pool>. With it set,
	// each pod makes the intermediate's key in its own memory, asks the pool for a certificate of
	// 7 days at most for it with the pod's own Workload Identity credential, signs every bound
	// host's leaf with it, asks for the next with 2 days left whatever its life, but no sooner
	// than 5 minutes after it took that one, and answers GET /healthz 503 NO_INTERMEDIATE while
	// it holds none; BROKER_AIRLOCK_CA_CERT_FILE and BROKER_AIRLOCK_CA_KEY_FILE are then not
	// read. Unset, that mounted pair is the proxy's authority. A value of any other shape refuses
	// the start.
	ProxyCAPool string
	// BROKER_PROXY_RELEASE_ROOTS_FILE: a PEM file of root certificates every release carries in
	// addition to the root of the broker's own chain, so a command trusts a pod that signs under
	// any of them: a rollout hands out the authority the pods sign with today and the one they
	// sign with next at once. Read once at start; a file that cannot be read, holds no
	// certificate, or holds one that is no certificate authority refuses the start. Unset, a
	// release carries the root of the broker's own chain alone.
	ProxyReleaseRootsFile string
	// BROKER_PROXY_TEST_CA_URL: the base URL the pool's certificate requests go to in place of
	// https://privateca.googleapis.com: a stand-in of Certificate Authority Service (the ca stand
	// of cmd/dev-proxy-stands), which is sent no credential. Needs BROKER_PROXY_CA_POOL, an
	// absolute http or https URL. For the broker's local stack alone: refused with
	// KUBERNETES_SERVICE_HOST set, and on a production start, one whose store (BROKER_SECRETS_STORE)
	// is no development store.
	ProxyTestCAURL string
	// BROKER_PROXY_TEST_CLOCK_OFFSET_FILE: a file holding a Go duration ("0s", "120h1m") the
	// proxy's certificate authority adds to the system's clock, read again at every reading of
	// that clock, so a local check moves a running broker's leaves and its intermediate's
	// renewal days on by writing the file. A file that cannot be read or holds no duration at
	// start refuses the start. For the broker's local stack alone: refused with
	// KUBERNETES_SERVICE_HOST set, and on a production start.
	ProxyTestClockOffsetFile string
	// BROKER_INTROSPECTION_TEST_CLOCK_OFFSET_FILE: a file holding a Go duration ("0s", "1s") the
	// clock an introspection answer's valid_for is counted on (oauth.Config.IntrospectionNow) adds
	// to the system's clock, read again at every reading of that clock as
	// BROKER_PROXY_TEST_CLOCK_OFFSET_FILE's is, so a local check runs a broker whose clock is ahead
	// of its holders' by writing the file. The OAuth library's own token-expiry checks keep the
	// system's clock. A file that cannot be read or holds no duration at start refuses the start.
	// For the broker's local stack alone: refused with KUBERNETES_SERVICE_HOST set, and on a
	// production start.
	IntrospectionTestClockOffsetFile string
	// BROKER_PROXY_TEST_RENEWAL_MARGIN: how long before its intermediate's end a broker asks
	// for the next one, a Go duration of 0 or more, in place of 2 days; check k27's negative
	// control sets 0, where the pod asks only once its intermediate has ended. Needs
	// BROKER_PROXY_CA_POOL. For the broker's local stack alone: refused with
	// KUBERNETES_SERVICE_HOST set, and on a production start. Nil is unset.
	ProxyTestRenewalMargin *time.Duration
	// BROKER_AIRLOCK_IDLE_SECONDS: how long one proxy connection may go with no byte in either
	// direction before the proxy closes it, default 300, between 10 and 3600. A connection
	// carries a grant's placeholders, so an abandoned one is state the broker holds for a
	// command that is gone; a short bound costs a long-polling client its connection, which it
	// opens again.
	AirlockIdleSeconds int
	// BROKER_AIRLOCK_CLUSTER_RANGES: the broker cluster's own Service range, and each of its
	// pod and node ranges that RFC 1918 does not already make private, as a comma-separated list
	// of CIDR prefixes, IPv4 or IPv6, such as 34.118.224.0/20. The airlock proxy refuses to dial
	// an address inside any of them, as it refuses a private one: a GKE Service range is global
	// unicast, so without this a command under an airlock grant could tunnel to a ClusterIP of the
	// cluster the broker runs in. Each prefix is read as its network (34.118.230.7/20 is
	// 34.118.224.0/20); an empty element, a prefix that does not parse and an IPv4-mapped IPv6
	// prefix refuse the start, naming the element's position. With a BROKER_PROFILES_FILE that
	// declares a kind or holds a dpop block and KUBERNETES_SERVICE_HOST set to a non-empty
	// value, which Kubernetes sets in every container to the address of the cluster's kubernetes
	// Service, it is required, and the start is refused unless KUBERNETES_SERVICE_HOST is an IP
	// address inside one of the ranges, so a list that misses the cluster's Service range cannot
	// pass silently. Outside a cluster (KUBERNETES_SERVICE_HOST empty or unset), and with no proxy
	// block, it is optional.
	AirlockClusterRanges []netip.Prefix
	// BROKER_PROXY_PRIVATE_UPSTREAM: whitespace-separated <host>=<url> entries, such as
	// dispatch.example-tailnet.ts.net=http://dispatch.dispatch.svc.cluster.local:8766, one per bound
	// host: each host a proxy block of kind dpop binds, whose allowed requests the proxy sends to its
	// own url, an address inside the broker's own cluster, in place of the host's own address. It is
	// the one exception to the proxy's refusal of private addresses and of
	// BROKER_AIRLOCK_CLUSTER_RANGES: the proxy dials a url's host only when every address it
	// resolves to is in a range a destination may be in - private, 100.64.0.0/10 or inside
	// BROKER_AIRLOCK_CLUSTER_RANGES - and none is loopback, link-local, unspecified, multicast, the
	// IPv4 broadcast address, in 0.0.0.0/8, a cloud metadata server's IPv6 address, or an IPv6
	// address that carries an IPv4 address (NAT64, 6to4, Teredo, IPv4-compatible,
	// IPv4-translated, ISATAP, 64:ff9b:1::/48) (netaddr.DestinationRefusal), and a tunnel or a
	// plain-HTTP request to those addresses stays refused. The request keeps the host as its Host
	// header, and the DPoP proof of a dpop block still names https:// and the host. Unset, the
	// proxy sends every bound host's request to that host's own address. The start is refused,
	// naming the setting and the fault and quoting no part of a url a credential can sit in, for a
	// host named twice, for the setting without BROKER_PROFILES_FILE, for a host that is not one
	// lower-case host name, for a url that is not http or https, names no host or a port outside 1
	// to 65535, or carries a user, a path other than /, a query or a fragment, and for a url whose
	// host every dial refuses - an address netaddr.DestinationRefusal refuses on a broker of these
	// BROKER_AIRLOCK_CLUSTER_RANGES, localhost or a name under .localhost, with or without a
	// trailing dot - unless BROKER_AIRLOCK_TEST_DIAL_ALLOW names that host and port; and, where the
	// broker reads the profiles file (ProxyMintedRules), unless every destination's host is bound
	// by a dpop block, every dpop block binds one destination's host alone, with a non-empty allow
	// list, carried in Authorization alone, and no block of another kind binds it.
	ProxyPrivateUpstreams []PrivateUpstream
	kubernetesServiceHost string
	// BROKER_AIRLOCK_TEST_GITHUB_API_BASE: the base URL a github-app secret is minted against,
	// in place of https://api.github.com, so a release of one mints at a stand-in GitHub
	// (internal/cipher/proxyrules/proxyrulestest, cmd/dev-proxy-stands). For the broker's local
	// stack alone: a production start, one whose store (BROKER_SECRETS_STORE) is no development
	// store, is refused naming it.
	AirlockTestGitHubAPIBase string
	// BROKER_AIRLOCK_TEST_GITHUB_API_HOST: the host for conditional GET caching and calls
	// that carry the App's JSON Web Token, in place of api.github.com. It is a lower-case
	// host name with no wildcard or port. For the broker's local stack alone: a production
	// start refuses this setting.
	AirlockTestGitHubAPIHost string
	// BROKER_AIRLOCK_TEST_GOOGLE_TOKEN_URL: the token endpoint a google-login secret is
	// refreshed at, in place of https://oauth2.googleapis.com/token, so a release of one mints
	// at a stand-in Google. For the broker's local stack alone: a production start, one whose
	// store (BROKER_SECRETS_STORE) is no development store, is refused naming it.
	AirlockTestGoogleTokenURL string
	// BROKER_AIRLOCK_TEST_ANTHROPIC_TOKEN_URL: the token exchange an anthropic-federation secret
	// is minted at, in place of https://api.anthropic.com/v1/oauth/token, so a release of one
	// mints at a stand-in Anthropic (cmd/dev-proxy-stands). For the broker's local stack alone: a
	// production start, one whose store (BROKER_SECRETS_STORE) is no development store, is
	// refused naming it.
	AirlockTestAnthropicTokenURL string
	// BROKER_AIRLOCK_TEST_IAM_CREDENTIALS_URL: the origin the anthropic-federation minter reads
	// a bound account's Google identity token at (IAM Service Account Credentials'
	// generateIdToken), in place of https://iamcredentials.googleapis.com, so a release of one
	// presents an identity token a stand-in IAM minted. For the broker's local stack alone: a
	// production start, one whose store (BROKER_SECRETS_STORE) is no development store, is
	// refused naming it.
	AirlockTestIAMCredentialsURL string
	// BROKER_AIRLOCK_TEST_TAILSCALE_TOKEN_URL: the token exchange a tailscale-federation secret is
	// minted at, in place of https://api.tailscale.com/api/v2/oauth/token-exchange, so a release of
	// one mints at a stand-in Tailscale. For the broker's local stack alone: a production start,
	// one whose store (BROKER_SECRETS_STORE) is no development store, is refused naming it.
	AirlockTestTailscaleTokenURL string
	// BROKER_AIRLOCK_TEST_KUBERNETES_ADDRESS: the <host>:<port> of the cluster API an azure-login
	// secret's TokenRequest mint is made at, in place of the address in KUBERNETES_SERVICE_HOST
	// and KUBERNETES_SERVICE_PORT, so a release of such a secret mints at a stand-in cluster
	// while the broker's own KUBERNETES_SERVICE_HOST stays empty, as a broker outside a cluster
	// has it. Empty is that address. A value with no host or no port refuses the start. For the
	// broker's local stack alone: a production start, one whose store (BROKER_SECRETS_STORE) is
	// no development store, is refused naming it.
	AirlockTestKubernetesAddress string
	// BROKER_AIRLOCK_TEST_KUBERNETES_TOKEN_FILE: the file of the token an azure-login secret's
	// TokenRequest mint presents to the cluster's API, in place of the pod's mounted
	// ServiceAccount token (/var/run/secrets/kubernetes.io/serviceaccount/token), so a release of
	// such a secret mints at a stand-in cluster as a pod. Read again at each such mint; empty is
	// the mounted file. For the broker's local stack alone: a production start, one whose store
	// (BROKER_SECRETS_STORE) is no development store, is refused naming it.
	AirlockTestKubernetesTokenFile string
	// BROKER_AIRLOCK_TEST_KUBERNETES_CA_FILE: a PEM file of the CA an azure-login secret's
	// TokenRequest mint trusts the cluster's API by, in place of the CA mounted beside the pod's
	// token (/var/run/secrets/kubernetes.io/serviceaccount/ca.crt), so the mint trusts a stand-in
	// cluster's certificate. Read again at each such mint; empty is the mounted file. For the
	// broker's local stack alone: a production start, one whose store (BROKER_SECRETS_STORE) is
	// no development store, is refused naming it.
	AirlockTestKubernetesCAFile string
	// BROKER_AIRLOCK_TEST_DIAL_ALLOW: whitespace-separated <host>:<port> addresses the airlock
	// proxy may dial although the address they resolve to is one it never dials - a loopback,
	// cluster, link-local or private address. It is a list rather than a switch for loopback
	// because a local stack needs both at once: its stand-in services on loopback reachable,
	// and the broker's own loopback port still refused. For the broker's local stack alone: a
	// production start, one whose store (BROKER_SECRETS_STORE) is no development store, is
	// refused naming it.
	AirlockTestDialAllow []string
	// BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE: a PEM file of extra roots the airlock proxy
	// verifies a service's certificate against on its own calls upstream, beside the host's
	// own roots, so it trusts a stand-in service's certificate. Read once at start, and a file
	// it cannot read or that holds no certificate refuses the start. For the broker's local
	// stack alone: a production start, one whose store (BROKER_SECRETS_STORE) is no development
	// store, is refused naming it.
	AirlockTestUpstreamCAFile string
	// BROKER_AIRLOCK_TEST_RESOLVE: whitespace-separated <host>=<address> entries, each an IP
	// address the airlock proxy reads that host as having and dials it at, in place of what
	// the resolver answers. It is how a client that resolves a real name of its own - az, the
	// AWS client - reaches a stand-in service through the proxy. An entry may name a port
	// beside the address, <host>=<address>:<port> ([<address>]:<port> for IPv6), which the
	// proxy dials in place of the port the CONNECT named (ProxyTestDialPorts), so a stand-in
	// on loopback needs no privileged port 443. A host named twice is refused, and so is an
	// address given two ports. For the broker's local stack alone: a production start, one whose
	// store (BROKER_SECRETS_STORE) is no development store, is refused naming it.
	AirlockTestResolve map[string]netip.Addr
	ProxyTestDialPorts map[netip.Addr]uint16
	// BROKER_AIRLOCK_TEST_KEEP_VALUES: with it true, the airlock proxy keeps a grant's values
	// across the reread of one of its names, past the five-minute margin before a minted
	// token's expiry and past the ten minutes it holds a stored value, rather than reading and
	// minting again. It is the negative control of the check those belong to. For the broker's
	// local stack alone: a production start, one whose store (BROKER_SECRETS_STORE) is no
	// development store, is refused naming it.
	AirlockTestKeepValues bool
	// BROKER_AIRLOCK_TEST_NO_KIND: with it true, the airlock proxy reads every rules entry as
	// having no kind, so an azure entry's exchange and an aws entry's signing are off and each
	// takes the plain header swap. It is the negative control of the check those two kinds
	// belong to. For the broker's local stack alone: a production start, one whose store
	// (BROKER_SECRETS_STORE) is no development store, is refused naming it.
	AirlockTestNoKind bool
	// BROKER_AIRLOCK_TEST_AZURE_AUTHORITY: the host of the token authority the airlock proxy
	// makes every exchange of an azure entry's federated token at, in place of
	// login.microsoftonline.com, so the exchange is made at a stand-in Microsoft. A host name an
	// airlock rules entry can bind, in lower case and with no "*."; anything else refuses the
	// start. For the broker's local stack alone: a production start, one whose store
	// (BROKER_SECRETS_STORE) is no development store, is refused naming it.
	AirlockTestAzureAuthority string
	// BROKER_JUDGE_MODEL_URL: the model endpoint's absolute HTTP(S) URL. The model settings
	// are all-or-none. With none set, human-tier requests wait for a person.
	JudgeModelURL string
	// BROKER_JUDGE_MODEL: the id of the model the judge asks, as the endpoint at
	// BROKER_JUDGE_MODEL_URL names it. Required with the rest of JudgeSettings.
	JudgeModel string
	// BROKER_JUDGE_MODEL_PROTOCOL: the wire protocol that endpoint speaks, one of
	// anthropic-messages (the default), openai-responses, openai-chat and azure-anthropic,
	// which are agentloop's four Run kinds; any other value refuses the start naming the
	// setting, the value and the choices. A value here requires the model settings.
	JudgeModelProtocol string
	// BROKER_JUDGE_MODEL_AUDIENCE: the audience of the Google identity token the broker
	// presents to the endpoint at BROKER_JUDGE_MODEL_URL, minted for the broker's own machine
	// identity, or for the service account BROKER_JUDGE_MODEL_ACCOUNT names when that is set.
	// Required with the rest of JudgeSettings.
	JudgeModelAudience string
	// BROKER_JUDGE_MODEL_ACCOUNT: optional, the Google service account, by its email, whose
	// identity token the judge presents to the endpoint at BROKER_JUDGE_MODEL_URL. With it set,
	// the broker mints that account's token for BROKER_JUDGE_MODEL_AUDIENCE at IAM Service
	// Account Credentials' generateIdToken, with includeEmail, spending the pod's own credential,
	// the access token its metadata server answers; it never reads the metadata server's identity
	// token and never falls back to it, and a mint that fails hands the request to its person with
	// an error naming the account and the audience. Unset, the judge reads the metadata server's
	// identity token as before. It is for a pod that runs as a bare Workload Identity principal,
	// whose metadata server mints no identity token. The broker's principal needs
	// roles/iam.serviceAccountOpenIdTokenCreator on that account, and the account's project needs
	// the IAM Service Account Credentials API (iamcredentials.googleapis.com) turned on.
	//
	// It requires the model settings. Its value is one user-managed Google service
	// account, <account id>@<project id>.iam.gserviceaccount.com in lowercase, held to
	// secrets.ValidServiceAccountEmail, and a Google-managed service agent is refused, as it is in
	// BROKER_SERVICE_ACCOUNT_SECRETS: Google's own services run as those accounts and the broker
	// must not be able to mint their tokens. Each refusal names the setting and the value.
	JudgeModelAccount string
	// BROKER_JUDGE_DISPATCH_URL, BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE: the Dispatch base
	// URL and the projected pod token file the broker trades for the judge's read credential.
	JudgeDispatchSettings
	// BROKER_JUDGE_DISPATCH_CHECK: optional startup read check, as KEY,UUID for a public issue
	// and an answered ask on that issue. The judge and project access must use the same URL.
	JudgeDispatchCheck *JudgeDispatchCheck
	// BROKER_JUDGE_TEST_SKIP_CHECKS: with it true, the judge's checks before the model are off,
	// so a request one of them would hold back is asked about anyway. It is the negative
	// control of the check the judge belongs to. For the broker's local stack alone: a
	// production start, one whose store (BROKER_SECRETS_STORE) is no development store, is
	// refused naming it.
	JudgeTestSkipChecks bool
	// BROKER_PROJECT_ACCESS_URL: the base URL of the Dispatch the broker asks whether a project
	// is private, whether a person may see it, what kind of member a person is, and which Slack
	// channels a private project's owner named (internal/cipher/projectaccess), an absolute
	// http(s) URL, read without the slashes it ends in. The token exchange asks it about the
	// projects a token names; a session's enrollment, about the projects its list names; each
	// release and airlock connection of a secret carrying a dispatch-project tag, about that
	// project and the credential's person; a project-channels secret asked for by a credential
	// naming a private project, about that project's channels; the approval page, the pending
	// lists and each decision, about the projects a request touches; and the model judge, about
	// whether a request is a private project's. Set, it also
	// holds a restricted member's agents to no secret: an enrollment under a machine login or a
	// pod login whose person Dispatch calls a restricted member is refused
	// (enroll.Service.Projects), a session such a person already had is denied every secret
	// (requests.Machine.Projects), and while Dispatch cannot say what kind of member a person is,
	// every enrollment under that person's login and every secret request and release of their
	// sessions is refused 503 MEMBER_KIND_UNCHECKABLE, and an approval of one decides nothing
	// (the approval page says it could not decide the request). The broker keeps the kind
	// Dispatch last answered for each person in person_member_kind (projectaccess.Client.Keep), so
	// while Dispatch does not answer a person it last answered a full member is served as one,
	// and only a person it last answered a restricted member, or of whom it keeps no kind, is
	// refused so. Set with
	// BROKER_PROJECT_ACCESS_TOKEN_FILE or not at all: with neither, the broker asks Dispatch
	// nothing of this. It then refuses every secret carrying a dispatch-project tag
	// (project-unchecked) and serves every other secret as before; a token that names no project,
	// and an operator entry's token, whose project that operator's own setting chose, are minted
	// as before; a person's trade that names a project, and a session enrollment that names
	// projects, are refused, since nothing could say that person may see them; and every other
	// enrollment and secret request is decided as before.
	ProjectAccessURL string
	// BROKER_PROJECT_ACCESS_TOKEN_FILE: the file holding the broker's own projected
	// ServiceAccount token for that Dispatch, minted for Dispatch's audience, which the broker's
	// client of its project access presents. Read when the broker asks and not at boot, through
	// ciphertoken.AccountToken, which reads the file again once what it last read is 30 seconds
	// old or 10 seconds from its expiry, and presents no token that near its expiry. Set with
	// BROKER_PROJECT_ACCESS_URL or not at all.
	ProjectAccessTokenFile string
	// BROKER_PROJECT_REPOSITORIES_URL: the base URL of the Dispatch the broker asks which
	// repositories a project's issues resolve to (GET /api/v2/access/projects/{key}/repositories,
	// internal/cipher/projectrepos), an absolute http(s) URL, read without the slashes it ends in.
	// It is separate from BROKER_PROJECT_ACCESS_URL. An edge listener's GET
	// /v1/project-repositories relays its answer. Set it with BROKER_PROJECT_REPOSITORIES_TOKEN_FILE
	// or not at all; without both, the edge listener receives 503 REPOSITORIES_UNKNOWN.
	ProjectRepositoriesURL string
	// BROKER_PROJECT_REPOSITORIES_TOKEN_FILE: the file holding the broker's own projected
	// ServiceAccount token for Dispatch's audience, which the broker presents on every read at
	// BROKER_PROJECT_REPOSITORIES_URL. Read when the broker asks and not at boot, through
	// ciphertoken.AccountToken, which reads the file again once what it last read is 30 seconds
	// old or 10 seconds from its expiry, and presents no token that near its expiry. Set with
	// BROKER_PROJECT_REPOSITORIES_URL or not at all.
	ProjectRepositoriesTokenFile string
	// BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL: a test's projectaccess.Client.FailureTTL, from 1ms to
	// 2s: how long a person's read of Dispatch that failed is the answer to that person's next
	// reads, how long an unknown member kind is kept, and how long a call may be in flight before
	// a later read stops joining it. Unset, it is 0 and the client keeps its 2 s. It needs
	// BROKER_PROJECT_ACCESS_URL, and a start that sets it without one is refused. For tests alone:
	// every ordinary build of the broker refuses it (cmd/cipherd), and so does a broker in a
	// cluster (KUBERNETES_SERVICE_HOST set) or on a store that is no development store.
	ProjectAccessTestFailureTTL time.Duration
	// BROKER_HOLD_REQUIRES_DEADLINE: true on the broker of a deployment whose Dispatch runs behind
	// Identity-Aware Proxy (DISPATCH_IDENTITY=iap), and unset or false everywhere else. With it
	// true, the hold of refused people (internal/cipher/hold) serves Dispatch's answer that a
	// person is not held only with the deadline such a Dispatch puts on it (not_held_until), so an
	// answer naming none is refused 503 HOLD_UNCHECKABLE, and refuses a person of whom the broker
	// keeps no answer while Dispatch cannot be asked instead of serving them unchecked; and the
	// hold's refusals say that the Workspace Directory, not a sign-in, ends a hold. It needs
	// BROKER_PROJECT_ACCESS_URL, which builds the hold: true without it, the start is refused, since
	// that broker would hold nobody. Anything strconv.ParseBool does not read is refused.
	HoldRequiresDeadline bool
	// BROKER_AZURE_TOKEN_FILE: the path of the broker pod's projected ServiceAccount token, which
	// the one secret BROKER_AZURE_LOGIN_SECRET names releases, and no other azure-login secret,
	// default /var/run/secrets/azure/tokens/azure-identity-token. Read only on release, not at
	// boot, and read anew each time so the rotated token is used. The token's exp claim supplies
	// the released expires_at; an unreadable, malformed or expired token refuses that release.
	// Mount the projection read-only in the broker container alone, with audience
	// api://AzureADTokenExchange and a one-hour lifetime. Only one Entra identity may trust this
	// ServiceAccount subject: a released token can sign in to any identity that does.
	AzureTokenFile string
	// BROKER_TAILSCALE_TOKEN_FILE: the path of the broker pod's projected ServiceAccount token that
	// each tailscale-federation secret's mint trades for a Tailscale access token. Read anew at each
	// mint, so a rotated token is used without a restart, and not at boot. Unset (the default),
	// every such mint is refused; an unreadable file, or one that holds no JSON Web Token, refuses
	// that mint. Give the projection the audience of the federated identity the secret names, by
	// default api.tailscale.com/<client id>: Tailscale refuses a token of any other audience. Set it
	// with BROKER_TAILSCALE_FEDERATION_SECRET or not at all: the start is refused with one alone.
	TailscaleTokenFile string
	// BROKER_TAILSCALE_FEDERATION_SECRET: the one tailscale-federation agent secret the broker mints
	// for and the one client id that secret may name, as one <SECRET NAME>=<client id> pair, such as
	// TAILNET_READ_TOKEN=exampleCNTRL-exampleCNTRL. The name is the stored secret's agent-secret
	// name, uppercase or dotted, not its store id or its slug, and never a profile's: a profile of
	// the bound secret mints under its source's binding. A client id is no secret, so a stored value
	// alone choosing it would let whoever may create an agent secret have the broker mint that
	// identity's token for a secret of their own. A mint happens only where this pair and the stored
	// value agree; any other is refused with secrets.ErrMintNotBound, logged class=binding, before
	// the broker reads the token file or asks Tailscale. The pair is one because the projected token
	// has the audience of one identity. A pair whose secret the store does not hold refuses nothing
	// at the start. Unset (the default), every such mint is refused. Set it with
	// BROKER_TAILSCALE_TOKEN_FILE or not at all: the start is refused with one alone.
	TailscaleFederationSecret secrets.TailscaleBinding
	// BROKER_AZURE_ISSUER: the issuer of the cluster's ServiceAccount tokens, for example
	// https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/cipher.
	// An azure-login secret other than the one BROKER_AZURE_LOGIN_SECRET names, or a profile of
	// one, mints a token of its own ServiceAccount, named as the stored secret, in the namespace
	// cipher-azure, through the cluster's TokenRequest API; that token's iss claim is compared
	// exactly with this value, and a token of any other issuer is refused and nothing is released.
	// Empty (the default) refuses every such mint, and the cluster's API gets no call. A set value
	// that is not an absolute https URL, or that holds a user name, a password, a query or a
	// fragment, refuses the start, and the refusal does not quote it. It does not change the
	// secret BROKER_AZURE_LOGIN_SECRET names.
	AzureIssuer string
	// BROKER_KMS_APP_SECRETS: the one Cloud KMS key version each github-app-kms agent secret may
	// have the broker sign the App's JSON Web Token with, whitespace-separated
	// <SECRET NAME>=<key version> entries, such as
	// github.legion=projects/acme/locations/us-central1/keyRings/github-apps/cryptoKeys/legion/cryptoKeyVersions/1,
	// keyed by the stored secret's name (secrets.GitHubApp.KMSKeyVersions, which the broker fills
	// from it). Neither field of such a secret's value is secret, so a stored value alone choosing
	// the key version would let whoever may create an agent secret copy the App's value into a
	// secret of their own and have the broker sign as the App for it. A release signs only where
	// this binding and the stored value name the same version; either missing or the two
	// disagreeing is refused with secrets.ErrMintNotBound, logged class=binding, before anything
	// is signed, and the policy refuses such a secret value-malformed at its first read. Unset, no
	// github-app-kms secret is bound and none is served.
	KMSAppSecrets map[string]string
	// BROKER_GOOGLE_SESSION_SECRETS: binds each stored google-session secret to a
	// full Cloud KMS key version. Unset, no google-session secret can sign.
	GoogleSessionSecrets map[string]string
	// BROKER_SLACK_CHAIN_KMS_KEY: the Cloud KMS CryptoKey that encrypts and decrypts Slack
	// login chains. Unset, the broker refuses every slack-login mint.
	SlackChainKMSKey string

	// BROKER_GITHUB_APP_OPERATIONS, BROKER_GITHUB_APP_REPOSITORIES: the App each caller of POST
	// /v1/github/app-operations makes its operations as, and the repositories each account's
	// operations may name. BROKER_GITHUB_APP_OPERATIONS is whitespace-separated
	// <caller>=<SECRET NAME>:<App id> entries, such as dispatch=WIDGETS_APP:123456. The caller is
	// a name of BROKER_API_ACCOUNTS that holds App operations (api.AppOperationsOf): dispatch or
	// legion-daemond, each named once. The secret is the stored github-app or github-app-kms
	// secret the operations are signed as, by its agent-secret name, never a profile's; the App id
	// is the App that secret's value must name, a run of digits, so a value rewritten to name
	// another App makes no operation (503 APP_BINDING_MISMATCH). These are the
	// deployment's own, never a request's: the body of an operation names no App, secret or
	// credential. Unset, no caller is bound and every operation is refused 503
	// APP_OPERATIONS_UNBOUND; the rest of the broker serves as before. Which operations a caller
	// may make is the broker's own table, not this setting's. BROKER_GITHUB_APP_REPOSITORIES is
	// whitespace-separated <account>=<pattern>[,<pattern>…] entries, the account written as
	// BROKER_API_ACCOUNTS writes it and each pattern owner/name or owner/*, such as
	// system:serviceaccount:legion-acme:legion-daemon=acme/widgets,acme/*. It is the account's and
	// not the caller name's, since every project's daemon calls as legion-daemond and each may name
	// only its own project's repositories: an operation naming a repository outside its account's
	// list, getRepositoryInstallation's, is 403 APP_REPOSITORY_NOT_PERMITTED before anything is
	// signed. An account no entry names keeps its operations unscoped. Each account's list is kept
	// on its BROKER_API_ACCOUNTS entry (api.Account.Repositories), not in this field.
	AppOperations map[string]appops.Binding
	// BROKER_DIRECTORY_URL: the base URL of the Directory API the broker reads each group's
	// members at (internal/cipher/groups), an absolute https URL, or http to a loopback host for a
	// run on one machine, since the reader account's token goes to it; read without the slashes it
	// ends in. Unset, it is Google's own, https://admin.googleapis.com; a test sets it to its
	// stand-in. The broker calls it only when a served secret names a group, as its owner or in
	// its requesters, and only its members.list, with the token of the reader account
	// BROKER_DIRECTORY_ACCOUNT names.
	DirectoryURL string
	// BROKER_DIRECTORY_ACCOUNT: the reader account, the one Google service account whose token the
	// broker reads group members with (internal/cipher/groups): a user-managed account, by its
	// email, that holds Workspace's Groups Reader role and no other, and on which the broker's own
	// credential holds roles/iam.serviceAccountTokenCreator. The broker mints its access token at
	// IAM Service Account Credentials' generateAccessToken with the one scope
	// admin.directory.group.member.readonly, spending its own credential, and sends that token to
	// the Directory API alone: the Admin SDK refuses a pod's own metadata-server token. Unset, the
	// broker reads no group, and every group a secret names admits nobody. Load refuses an address
	// that is no user-managed service account's, a Google-managed service agent, and an account
	// BROKER_SERVICE_ACCOUNT_SECRETS binds to a secret, since a grant of that secret would release
	// the token the group read uses.
	DirectoryAccount string
	// BROKER_SERVICES: the registered services, whitespace-separated name=<service account>
	// entries, such as legion-daemon=system:serviceaccount:legion:legion-worker. A name (lowercase
	// letters, digits and hyphens, at most 64, not shared) is what a secret's owner tag may name; the
	// service account (system:serviceaccount:<namespace>:<name>) is one the service's pods run as. A
	// service may be named for several accounts, one entry each, but each account is given once and
	// proves exactly one service. A session is the service's when a launcher logged in as the
	// service, or as a service whose BROKER_SERVICE_ENROLLERS entry lists it, enrolled it and it is
	// a pod whose projected token proved it runs as one of that service's accounts. A machine
	// login's service name is the machine's own claim, approved by whoever its login names, so the
	// pod's verified service account is what proves the service, and an account bound to two names
	// would prove neither. A namespace's default account
	// (system:serviceaccount:<namespace>:default) is refused: every pod in the namespace whose spec
	// names no account runs as it and can mount a token of an audience BROKER_K8S_OIDC_AUDIENCE
	// lists, so it proves nothing about which pods are the service's. An entry names no issuer: a
	// pod of a listed account enrolls with a token of any issuer BROKER_K8S_OIDC_ISSUER names. Keyed
	// by account, each answering its service. A secret owned by a listed service goes at once to
	// those pods and is refused to every other session. Unset, no service is registered, and a
	// secret whose owner tag names one is refused as owner-tag-malformed.
	ServicesByAccount map[string]string
	// BROKER_SERVICE_LOGINS: the ServiceAccounts that log in as a service with their own projected
	// token (POST /v1/launcher-credentials/token), and that authenticate the routes a service
	// calls as itself (serviceAuth: POST /v1/oauth/exchange/pod-sessions, where a deployment's
	// daemon registers a pod it starts under a session name, and POST
	// /v1/oauth/exchange/pod-sessions/release, where it releases the names it registered). A
	// login authenticates the caller of those routes and is not what lets it register a pod:
	// BROKER_POD_REGISTRARS carries the registration's authority, since a session pod logs in
	// here too. Whitespace-separated <service>=<service account>[=<issuer name>[,<issuer name>…]]
	// entries, such as legion-daemon=system:serviceaccount:legion-system:legion-daemon-legion=first.
	// Each account (system:serviceaccount:<namespace>:<name>, named exactly: there is no wildcard)
	// logs in as the one service its entry names and is given once; one service may have several
	// accounts, one per machine. Its token is taken only from the issuers its entry names, by their
	// names in BROKER_K8S_OIDC_ISSUER, and an entry that names none takes the first issuer of that
	// list alone, so an entry written for one cluster keeps its meaning while that cluster stays
	// first in the list. A namespace's default account is refused, since every pod there that names
	// no account runs as it. An account BROKER_SERVICES binds for a service's pods may be listed
	// here as well, which is a pod of that account enrolling itself: every such pod holds a token
	// for the account, so each of them logs the service in, and what keeps one of them from
	// enrolling another is enroll.Service.podUnderTokenLogin, which gives such a login the one pod
	// whose token made it and answers ErrPodSelfEnrollOnly for any other pod UID. Keyed by account,
	// each answering its service and the names of its issuers. A token whose subject is not listed,
	// or is listed and comes from an issuer its entry does not name, is refused (403
	// ACCOUNT_NOT_LISTED), and a credential an account's login issued stops authenticating once its
	// entry is gone or no longer names the issuer of the token that made it. An entry naming an
	// issuer the list does not hold or naming one twice, and any issuer name while
	// BROKER_K8S_OIDC_ISSUER is one bare URL or unset, refuse the boot. Needs
	// BROKER_K8S_OIDC_ISSUER, whose tokens it trusts. Unset, no service logs in with a token.
	//
	// A login of an account that BROKER_POD_OPERATORS maps to a person acts for that person, when
	// the login token is bound to a pod of the account. No other login of this setting acts for a
	// person: the credential of each other login has no operator. A mapped account is held to
	// rules that no other account of this setting is held to, and PodOperators lists them. Among
	// them are these two. BROKER_SERVICES must not bind a mapped account, though the paragraph
	// above lets BROKER_SERVICES bind any other account listed here. A mapped account
	// authenticates none of the routes a service calls as itself: serviceAuth refuses it
	// 403 PERSON_ACCOUNT. A mapped account's token is held to the issuers its entry here names, as
	// every other account's is.
	ServiceLogins map[string]enroll.ServiceLogin
	// BROKER_SERVICE_ENROLLERS: the services whose logins may enrol the pods of another service,
	// whitespace-separated <enroller service>=<pod service> entries, such as
	// legion-daemon=legion-worker. A token login of service E (BROKER_SERVICE_LOGINS) enrols a pod
	// whose account BROKER_SERVICES binds to service S where S is E, as with the setting unset, or
	// where an entry lists E=S (enroll.Service.launches). The login that made the enrollment of
	// such a pod that does not run as the login's own account ends it while its credential
	// authenticates, whatever BROKER_SERVICES and this setting say. A credential authenticates
	// only while BROKER_SERVICE_LOGINS names its account (enroll.Service.tokenLoginListed). Each
	// pod's login is a credential of its own: a later login from the same pod, a restarted
	// process's, is that login, and a replaced pod's login, another token login of the same
	// ServiceAccount and service, ends the enrollment only while BROKER_SERVICES binds the pod's
	// account to that service or to one this setting lists for it (enroll.Service.sameLauncher),
	// so this setting decides that end as it decides an enrollment. A login of another account or
	// service is refused NOT_ENROLLING_CREDENTIAL, and a person's login OPERATOR_MISMATCH. Such a
	// pod asks for secrets as S, never as E (enroll.PodService, read by
	// requests.Machine.requester). Keyed by the enroller service, each answering the pod services
	// its entries list, in the order given. Refused at start, naming the entry: one not of that
	// form, an E that no BROKER_SERVICE_LOGINS entry logs in as, and an S that no BROKER_SERVICES
	// entry binds an account to. E is read from the logins and not from BROKER_SERVICES, since a
	// launcher's service need own no pod account: a deployment may bind its workers' accounts to
	// legion-worker and no account to legion-daemon, the service its daemon logs in as. An entry
	// given twice is one pair. A person's pod login (BROKER_POD_OPERATORS) enrols its own pod
	// alone, whatever this lists. Unset or empty, each login enrols, beside its own pod, only the
	// pods of its own service; the login that made an enrollment under the setting still ends it
	// after the setting is removed, while its credential authenticates.
	ServiceEnrollers map[string][]string
	// BROKER_POD_REGISTRARS: who may register which pods at POST /v1/oauth/exchange/pod-sessions,
	// whitespace-separated <registrar account>=<pod account> entries, such as
	// system:serviceaccount:legion-system:legion-daemon-legion=system:serviceaccount:legion:legion-worker,
	// one entry per pair. Each account is a ServiceAccount subject
	// (system:serviceaccount:<namespace>:<name>, named exactly), the rule BROKER_SERVICE_LOGINS
	// holds its accounts to: the registrar is the account the caller logs in as on that route,
	// and the pod account the subject of the pod token the registration's body carries. An entry
	// names no issuer: the registrar's own token is held to the issuers its BROKER_SERVICE_LOGINS
	// entry names, and the pod token may come from any issuer BROKER_K8S_OIDC_ISSUER names. The
	// pod account may instead be an OIDC issuer's workload account,
	// oidc:<issuer name>:<account claim value>, of an issuer BROKER_OIDC_ISSUERS names and listed
	// by a BROKER_OIDC_ACCOUNTS entry, whose registration token that issuer signs; the registrar
	// stays a ServiceAccount subject. Such a pod side is refused at start, naming the setting and
	// the entry, when its issuer or its account is not listed. The
	// route admits a registration only where an entry pairs the two, and refuses every other one
	// 403 POD_REGISTRAR_NOT_LISTED, naming both accounts. This list, and not BROKER_SERVICE_LOGINS,
	// is the registration's authority: a session pod logs in as a service too, and must not
	// register a pod whose token it holds for a session name of its choosing. A registrar may be
	// paired with several pod accounts and a pod account with several registrars; an account
	// paired with itself is a daemon registering the sibling pods of its own account, and the
	// route still refuses it the pod it runs in (403 POD_CALLER_IS_THE_POD). Refused at start,
	// naming the setting and the entry: an entry without exactly one "=", an account of any other
	// form (a google: one included), a namespace's default account, which every pod there whose
	// spec names no account runs as, and a pair given twice; the list set without
	// BROKER_K8S_OIDC_ISSUER, whose tokens both accounts present; and a registrar that
	// BROKER_POD_OPERATORS maps to a person (mappedAccountRefusal). A registrar
	// BROKER_SERVICE_LOGINS does not list is not refused, since the list may be derived from another source than the
	// logins and a refusal would turn that into an outage: it registers nothing, and the boot
	// logs a WARN line naming it. Unset, the broker starts and the route admits no registration,
	// so a deployment sets this list before its first daemon sets exchange_audience. The token
	// exchange does not read it: a registration written while its entry stood is honoured until
	// it lapses, so taking an entry out stops that registrar's new registrations at once and its
	// old ones within 24 hours.
	PodRegistrars api.PodRegistrars
	// BROKER_RESTRICTED_POD_SERVICES: pod accounts that each have one registrar, whitespace-separated
	// <service>=<pod account>=<registrar account> entries. An entry binds the pod account to the
	// service, as BROKER_SERVICES does, and pairs it with its registrar, as BROKER_POD_REGISTRARS
	// does; this map holds each pod account's one registrar. Refused at start, naming the setting:
	// an entry without exactly two "=", a service that is not lowercase letters, digits and
	// hyphens of at most 64, the service "shared", the owner of a secret nobody owns alone, or
	// "person", the login service of every person's pod, an account of another form or a namespace's
	// default account, a pod account named twice, one that BROKER_SERVICES binds or
	// BROKER_POD_REGISTRARS names as a pod account, a service that is not registered, a registrar
	// that is the pod account or does not log in as the service (BROKER_SERVICE_LOGINS), and a pod
	// account that no exchange entry names with exactly one pod issuer. Unset or empty, it sets
	// nothing.
	PodEnrollmentRegistrars map[string]string
	// BROKER_PANE_REGISTRARS: the machine identities whose box's daemon may register tmux pane
	// sessions at POST /v1/oauth/exchange/pane-sessions, whitespace-separated accounts, each as
	// BROKER_API_ACCOUNTS names one (a Kubernetes ServiceAccount subject,
	// system:serviceaccount:<namespace>:<name>, or a Google service account's address), such as
	// system:serviceaccount:legion-system:legion-daemon-legion. A tmux daemon logs in to the
	// route with the machine subject token its own token exchange presents, and the route admits a
	// registration only from an identity this lists, compared by the principal the exchange
	// spells for it, and refuses every other one 403 PANE_REGISTRAR_NOT_LISTED, naming it. A
	// registration lets the pane proving one key trade under one session name, the role's, with
	// no machine token, as a sandbox session's trade gets it. Refused at start, naming the setting
	// and the entry: an account of no form this build reads. An account given twice is listed
	// once. Unset, the broker starts and the route admits no registration. The token exchange
	// does not read it: a registration written while its entry stood is honoured until it lapses
	// or its machine releases it, so taking an entry out stops that machine's new registrations
	// at once and its old ones within 24 hours.
	PaneRegistrars []identity.Account
	// BROKER_POD_OPERATORS: the Kubernetes accounts whose pods act for a person,
	// whitespace-separated <email>=system:serviceaccount:<namespace>:<name> entries, such as
	// ada@example.com=system:serviceaccount:example-ns:ada. The email is the person, in lower
	// case, as the person signs in (record.CanonicalLogin). A mapped account is an account that
	// this setting names. A person may have several mapped accounts. Keyed by account, each
	// answering its person. An entry names no issuer, as a BROKER_POD_REGISTRARS entry names
	// none: a mapped account's token is taken only from the issuers its BROKER_SERVICE_LOGINS
	// entry names, and a token of another issuer is refused 403 ACCOUNT_NOT_LISTED, as every
	// other account's is. So an entry ending in an issuer name is not of the form.
	//
	// A pod of a mapped account logs in with its own projected token, bound to that pod, and
	// enrols itself (agent-secrets enroll --pod --service <its login service>) under no session
	// name. That pod acts as the person at the broker, on the terms of the person's dev box. The
	// broker serves the person's own agent-tier secrets to the pod with no approval. A request for
	// one of the person's human-tier secrets waits for the person to approve each grant. A request
	// for another person's secret waits for its owner to approve it. Each mapped account logs in
	// under a login service of its own, which BROKER_SERVICE_LOGINS names for that account. A token
	// of a mapped account that is bound to no pod, such as one kubectl create token mints, logs in
	// for no person. An account that this setting does not name acts for no person at the broker,
	// also when BROKER_EXCHANGE_ACCOUNTS maps it to a person for Dispatch.
	//
	// The operator routes that list and revoke the person's machine logins and grants refuse such a
	// pod's login 403 PERSON_POD_LOGIN. The routes a service calls as itself refuse the mapped
	// account 403 PERSON_ACCOUNT. The broker reads this setting at each decision of what
	// the pod may do. So after the deployment removes an entry, or moves it to another person, the
	// enrollment that a pod of that account already holds acts for no person from its next call.
	//
	// The broker refuses to start in each case below, and the refusal names the entry or the
	// account. It refuses an entry that is not of the form above. It refuses a person that is not a
	// lower-case email. It refuses an account that is not system:serviceaccount:<namespace>:<name>.
	// It refuses a namespace's default account, because every pod of the namespace that names no
	// account runs as it. It refuses an account given twice, because one account acts for one
	// person. It refuses a mapped account that BROKER_SERVICE_LOGINS does not name. It refuses a
	// mapped account whose login service a BROKER_SERVICES entry names, because a secret could then
	// name that service as its owner. It refuses a mapped account that a BROKER_SERVICES entry
	// binds, because a launcher logged in as that service could then enrol the person's pods as its
	// own workers, with that service's secrets. It refuses a mapped account whose login service a
	// BROKER_VM_SERVICES entry names, because the broker registers the services of BROKER_SERVICES
	// and BROKER_VM_SERVICES alike as owners a secret may name. It refuses a mapped account that a
	// BROKER_EXCHANGE_ACCOUNTS entry maps to another person or lists with no person. It refuses a
	// mapped account that a BROKER_POD_REGISTRARS entry names as its registrar, because the
	// person's pod would then choose the session names other pods exchange under. It refuses a
	// mapped account that a BROKER_EXCHANGE_READ_ACCOUNTS entry names, because the exchange would
	// mint the person's pod a token that names a service and no person. It refuses a mapped
	// account that a BROKER_EXCHANGE_JOB_ACCOUNTS entry names, because the exchange would mint the
	// person's pod a token that names the account as its service and no person. It refuses a
	// mapped account that a BROKER_API_ACCOUNTS entry names, because that caller's routes relay
	// decisions in the name the caller gives. It refuses a mapped account that a
	// BROKER_NATS_SERVICES entry names, because the NATS auth service would then answer a
	// connection of the person's pod with a service's NATS grant. It refuses a mapped account that
	// either side of a BROKER_SESSION_ACCOUNT_PAIRS pair names, because a pair lets the session
	// names the token exchange binds for the account and for the other account cross. It refuses
	// a mapped account that a BROKER_SESSION_HANDOVERS entry names as its to or, when it is a pod
	// principal, its from, because a handover lets the person's account's session names cross
	// with another principal's. Unset, the setting maps no account.
	PodOperators map[string]string
	// BROKER_PERSON_ROSTER_GROUPS: the role namespaces of the cluster a person's pods run on, each
	// with the Google group whose members are that role's people, whitespace-separated
	// <namespace>=<group address> entries (podperson.ParseRosters), such as
	// engineering=engineering@example.com research=research@example.com. A pod of such a namespace,
	// running as its podperson.SessionAccount, agent-session, which no BROKER_POD_OPERATORS,
	// BROKER_SERVICE_LOGINS or BROKER_SERVICES entry names, logs in with
	// `agent-secrets enroll --pod` and no --service, under the login service
	// podperson.LoginService, person, which no other setting may name, and acts for the person its
	// pod's owner label (podperson.OwnerLabel) names in BROKER_PERSON_DOMAIN, as an account
	// BROKER_POD_OPERATORS maps does: the broker serves the person's own agent-tier secrets to the
	// pod with no approval, and a request for one of the person's human-tier secrets waits for the
	// person. The broker asks the cluster (BROKER_PERSON_POD_API) at the pod's login, its enrolment
	// and each renewal whether it accepts the pod's token now and whom the pod's label names, and
	// admits the person only while the group of the pod's namespace lists them in a read two hours
	// old or newer, at every decision. The pod's session is named for its UID, pod/<UID>, and its
	// grants are bound to that UID, except where BROKER_PERSON_POD_ATTESTED_AFTER proves the
	// session the pod runs. Needs BROKER_PERSON_POD_ISSUER, BROKER_PERSON_POD_API,
	// BROKER_PERSON_POD_ACCOUNT, BROKER_PERSON_DOMAIN and BROKER_DIRECTORY_ACCOUNT, and refuses the
	// namespace trial. It refuses too a BROKER_API_ACCOUNTS, BROKER_EXCHANGE_ACCOUNTS,
	// BROKER_EXCHANGE_READ_ACCOUNTS, BROKER_EXCHANGE_JOB_ACCOUNTS, BROKER_NATS_SERVICES,
	// BROKER_POD_REGISTRARS, BROKER_SESSION_ACCOUNT_PAIRS or BROKER_SESSION_HANDOVERS entry that
	// names a roster namespace's agent-session account, since every member of that role can run a
	// pod as it (personPodAccountRefusal). Unset, no pod acts for a person but by
	// BROKER_POD_OPERATORS.
	PersonRosters map[string]string
	// BROKER_PERSON_POD_ATTESTED_AFTER: whitespace-separated namespace=RFC3339 entries of
	// roster namespaces on the person pods' issuer. An entry starts Sandbox attestation for Pods
	// created strictly after its cutoff, once controller-only admission of Pod owner references
	// and watch-only admission of the Sandbox's recorded session are in force: the broker then
	// reads the Pod's controller Sandbox (BROKER_PERSON_POD_ACCOUNT needs get on
	// sandboxes.agents.x-k8s.io there) and attests its UID for a trade under the session the watch
	// recorded on it (podperson.Persons.PersonOfPodForExchange). The Pod's enrollment takes that
	// session as its own name, and its grants follow its person, as the person's own session's
	// grants do, so the session's live grants come with it from the person's dev box or an earlier
	// pod of the session. Unset, the broker attests nothing.
	PersonPodAttestedAfter map[string]time.Time
	// BROKER_PERSON_POD_ISSUER: the name, in BROKER_K8S_OIDC_ISSUER, of the issuer of the cluster
	// a person's pods run on: an account of a namespace BROKER_PERSON_ROSTER_GROUPS names is a
	// person's pod's only in a token of that issuer, since the same namespace in another cluster
	// is another namespace.
	PersonPodIssuer string
	// BROKER_PERSON_POD_API: the base URL of that cluster's API server, an absolute https URL with
	// no path, or http to a loopback host for a run on one machine, since the reader account's
	// token goes to it. The broker creates a TokenReview there for each person's pod token it
	// takes, and reads the pod the review names.
	PersonPodAPI string
	// BROKER_PERSON_POD_ACCOUNT: the Google service account the broker reads that cluster as, by
	// its email: a user-managed account on which the broker's own credential holds
	// roles/iam.serviceAccountTokenCreator, whose cluster rights are create of tokenreviews and
	// get of pods in the roster namespaces alone. The broker mints its access token at IAM's
	// generateAccessToken, as it mints the directory reader's.
	PersonPodAccount string
	// BROKER_PERSON_DOMAIN: the one domain whose people the broker writes containers for
	// (BROKER_PERSON_CONTAINERS) and whose people a person's pod acts for
	// (BROKER_PERSON_ROSTER_GROUPS), a lowercase domain name such as example.com. A person signed
	// in as <local>@<this domain> stores a credential in <kind>.<local>; a person of any other
	// domain stores none, since two domains can hold one local part and a container's name holds
	// only that part. Required with BROKER_PERSON_CONTAINERS or BROKER_PERSON_ROSTER_GROUPS, and
	// refused with neither.
	PersonDomain string
	// BROKER_PERSON_CONTAINERS: the kinds of a person's container the broker writes for a person
	// signed in on their own machine (api's PUT /v1/operator/containers/{name}), a JSON list
	// policy.ParseContainerKinds reads, such as
	// [{"kind":"github","type":"github-app","tiers":["agent"],"github_owners":"example-org"}].
	// The broker writes those containers with its own store credential, so it refuses to start
	// with this set on a store it does not write (secretstore.Opened.Writer), and on a profiles
	// file that declares no kind of an entry's name, since each container goes behind its kind.
	// Unset, the broker writes no container.
	PersonContainers []policy.ContainerKind
	// BROKER_SESSION_ACCOUNT_PAIRS: pairs of Kubernetes service accounts that take each other's
	// session names, whitespace-separated <account>=<account> entries, each account
	// system:serviceaccount:<namespace>:<name> as BROKER_SERVICES writes one, such as
	// system:serviceaccount:example-ns:example-worker=system:serviceaccount:example-ns:example-project-worker.
	// A session name belongs to the principal that claimed it, and a pod's principal is the
	// account its projected token proves, so a pod moved to another account is refused the name
	// its role holds (oauthstore.Store.BindSession). Either account of a pair takes a session name
	// the other holds, by an enrollment or by a token exchange, and an enrollment under that name
	// takes what the name carries: the grants, the pending requests and the withheld secrets the
	// other account's enrollments of it hold that a login of the same account enrolled, since a
	// pod's grants follow its account and its launcher's (enroll.Service.carryPrincipal), so move the pods'
	// account and keep the launcher's. A pair works both ways, so moving the pods back needs no
	// change here. A pair does not chain: with A=B and B=C, C does not take a name A holds. A
	// name the configuration fixes for a principal, the session an entry of
	// BROKER_EXCHANGE_ACCOUNTS, BROKER_EXCHANGE_READ_ACCOUNTS, BROKER_EXCHANGE_JOB_ACCOUNTS,
	// BROKER_EXCHANGE_WORKFLOWS, BROKER_EXCHANGE_JOB_WORKFLOWS, BROKER_VM_EXCHANGE_ACCOUNTS or
	// BROKER_VM_EXCHANGE_JOB_ACCOUNTS names, is never taken. An account may be in several pairs. An
	// entry not of that form, a namespace's default account, an account paired with itself and a
	// pair given twice, in either order, are refused, and so is an account BROKER_POD_OPERATORS
	// maps to a person, on either side, since a person's account shares no session name with
	// another account. Each pair is held as its two accounts, in the order the setting gives them.
	//
	// A pair names no issuer, as a session name's holder names none (Provider.Principal):
	// a pod of either account reaches the pair only with a token the broker has already taken
	// where it came in, at an enrollment from an issuer BROKER_K8S_OIDC_ISSUER names, under a
	// login whose BROKER_SERVICE_LOGINS entry names the issuer of its own token, and at the token
	// exchange from an issuer the account's own exchange entry names. A token of any other issuer
	// is refused there, before any claim on a name, and so takes no name, paired or not.
	//
	// It is for an operator moving a deployment's pods from one account to another, and it must
	// be live on the broker before the deployment moves its pods to the new account: until then
	// each live role's new pod is refused its own session name (403 SESSION_HELD), and the role's
	// grants, pending requests and withheld secrets stay behind. While a pair stands, a pod of
	// either account can claim any name the other holds, not only its own role's, so remove the
	// pair once no live pod runs as the old account. Unset, no account is paired.
	SessionAccountPairs [][2]string
	// BROKER_SESSION_HANDOVERS: declared handovers of retained session names, a JSON list of
	// objects with the string fields session, from, to and, for a pod's account, registrar. For
	// example:
	// [{"session":"example-session","from":"person:ada@example.com","to":"account:system:serviceaccount:example-ns:example-worker","registrar":"system:serviceaccount:example-ns:example-daemon"}].
	// The token exchange lets the pod of to take session from from only after its existing
	// registration and key checks prove registrar's live registration of that pod under that
	// name, and only when the holder read under the name's row lock is exactly from. A later
	// pod of the same account claims the name as its own. An entry whose to is a person,
	// person:<login> with the login lowercased, names no registrar:
	// [{"session":"example-session","from":"google:example-box@example-project.iam.gserviceaccount.com","to":"person:ada@example.com"}].
	// Any claim by exactly that person, an enrollment or a token trade, takes the name, again only
	// when the locked holder is exactly from: it is how a person takes back a name a machine's own
	// identity, a pod's account or another holder kept, which no rule lets a person take. This is
	// the reviewed configuration's declaration, never the holder's consent: whoever may change and
	// deploy it may declare a handover from another principal.
	//
	// A handover changes that session name's claim alone. It moves no grant, request, login or
	// withheld secret, and an enrollment takes a name by an entry to a person alone. Removing an
	// entry after a swap gives nothing back. It never takes a fixed or reserved name, including a
	// name only a Legion daemon's own entry fixes. A refused claim keeps the same invalid_grant or
	// SESSION_HELD answer; when the locked holder is not from, the broker logs that holder at WARN
	// for the operator alone. A committed handover logs the replaced holder, session and new
	// principal at INFO.
	//
	// The broker refuses a value that is not a JSON list, an element that is not an object, an
	// unknown or missing field, a non-string or blank value, a to that is neither a dedicated pod
	// account's principal nor a person with a lowercased login, a registrar that is not a dedicated
	// ServiceAccount subject, a registrar beside a person, an entry from a person to that person,
	// an invalid, fixed or reserved session name, and two entries naming one session. It also
	// refuses an entry whose to, or whose from when it is a pod principal, BROKER_POD_OPERATORS
	// maps to a person, since a person's account shares no session name with another principal.
	// Unset, blank and [] declare no handover.
	SessionHandovers []oauthstore.SessionHandover
	// BROKER_LEGACY_SESSION_MOVE_ACCOUNT: the bare Kubernetes service-account subject whose live
	// session-name binding an attested person's pod may take for the session its Sandbox records.
	// The take ends every token that account holds under the name. Fixed and reserved names cannot
	// move. Introspection carries keyed prior registration evidence only from that Sandbox, for the
	// exact Envoy principal service:<subject>. Requires the destination's attestation cutoff and
	// watch-only admission of the move annotation to take effect. Unset, no legacy session-name
	// takeover or prior registration evidence is enabled. Releases before the take ended those
	// tokens read BROKER_SESSION_MOVE_LEGACY_ACCOUNT, which this one ignores (ignoredVars), so a
	// broker rolled back to one of them moves nothing.
	SessionMoveLegacyAccount string
	// BROKER_RESULT_GRANT_TEST_SECONDS: how long a result grant lasts, 1 to 900 seconds, in place
	// of the production lifetime (fifteen minutes, or BROKER_ACCESS_TOKEN_SECONDS when that is
	// shorter), so a local stack can watch a grant end. Unset, it is 0 and the production lifetime
	// holds. For the broker's local stack alone: a production start, one whose store
	// (BROKER_SECRETS_STORE) is no development store, is refused naming it.
	ResultGrantTestSeconds int
	Identity               boot.Settings
	// BROKER_ENVOY_URL: an Envoy listener the broker notifies, best effort, when a session's
	// pending request expires undecided or is denied by a broker that signs nobody in. Unset, the
	// broker sends nothing but what BROKER_ENVOY_WAKE_LANE has it publish. Leave it set for 72 hours
	// after BROKER_ENVOY_WAKE_LANE is set, so the notices first sent through the listener are sent
	// again there. Needs BROKER_ENVOY_ACCOUNT_TOKEN_FILE, the credential it calls the listener with.
	EnvoyURL string
	// BROKER_ENVOY_ACCOUNT_TOKEN_FILE: the broker's own projected Kubernetes ServiceAccount
	// token, which the broker presents to BROKER_ENVOY_URL as its bearer and reads as it reads
	// BROKER_PROJECT_ACCESS_TOKEN_FILE's (ciphertoken.AccountToken): the listener admits it as the
	// account it names, as it admits every caller's platform token, so no bearer is shared.
	// Required with BROKER_ENVOY_URL, and read only then.
	EnvoyAccountTokenFile string
	// BROKER_ENVOY_WAKE_LANE: brokerwake, the one value it takes, has the broker publish each such
	// notice itself, on notifications.envoy.brokerwake.<session>, in place of a send through
	// BROKER_ENVOY_URL. Set it only where every listener of the stack puts that subject in the
	// filter of each session's consumer, the hub's notification stream stores the lane and the hub
	// lets the broker's account publish there. The broker can look at none of these. Under an older
	// listener a notice counts as sent and no session gets it, and one that no stream stores is sent
	// again until it is 72 hours old and then given up. Unset,
	// each notice goes through BROKER_ENVOY_URL. A notice keeps the way it was first sent, so a
	// change of this setting moves later notices alone. Needs BROKER_ENVOY_WAKE_TOKEN_FILE.
	EnvoyWakeOnLane bool
	// BROKER_ENVOY_WAKE_TOKEN_FILE: the broker's own projected Kubernetes ServiceAccount token for
	// the hub's audience (BROKER_NATS_K8S_AUDIENCE of the broker that answers the hub's logins),
	// read afresh at each login, with which it connects to the hub as the user service to publish
	// on the lane that BROKER_ENVOY_WAKE_LANE names. Leave it and BROKER_ENVOY_WAKE_NATS_URLS as they
	// are for 72 hours after that setting is cleared, so the notices first published on the lane are
	// sent again there. Needs BROKER_ENVOY_WAKE_NATS_URLS or BROKER_NATS_URLS.
	EnvoyWakeTokenFile string
	// BROKER_ENVOY_WAKE_NATS_URLS: comma-separated NATS URLs of the hub that the wake lane is
	// published on, for a broker whose NATS auth service is off or answers another hub. It turns
	// that service neither on nor off. An entry is refused at start as one of BROKER_NATS_URLS is.
	// Unset, the lane uses BROKER_NATS_URLS. Needs BROKER_ENVOY_WAKE_TOKEN_FILE.
	EnvoyWakeURLs []string
	// BROKER_NATS_URLS, BROKER_NATIVE_NATS_URLS, BROKER_NATS_SEED_FILE, BROKER_NATS_ISSUER_SEED_FILE,
	// BROKER_NATS_XKEY_SEED_FILE, BROKER_NATS_SERVICES, BROKER_NATS_K8S_AUDIENCE,
	// BROKER_NATS_GOOGLE_AUDIENCE, BROKER_NATS_AWS_AUDIENCE, BROKER_NATS_ACCOUNT, BROKER_NATS_CLICKHOUSE_ISSUER,
	// BROKER_NATS_HOLD_READ, BROKER_NATS_STREAMS_OPERATOR_MADE, BROKER_NATS_HOLD_SIGNING_KEYS,
	// BROKER_NATS_HOLD_POOL_SIZE, BROKER_NATS_PATH_POOL_SIZE, BROKER_NATS_LOGIN_DATABASE_URL,
	// BROKER_NATS_LEGION_PROJECTS, BROKER_NATS_LISTENER_MACHINE_IDS, BROKER_NATS_WAKE_READERS,
	// BROKER_NATS_SERVER_NAMES, BROKER_NATIVE_NATS_SERVER_NAMES, BROKER_NATS_SESSION_PROFILES,
	// BROKER_NATS_NATIVE_SESSIONS, BROKER_NATS_NEW_SESSION_PATH, BROKER_NATS_NATIVE_INSTALL,
	// BROKER_NATS_PATHS_LET_IN: the NATS
	// auth service the broker runs (internal/cipher/natscallout), which the Envoy hub sends the authorization of every
	// connection its configuration lists no static user for, and which answers each with a NATS
	// user of that connection's own, and the NATS writer hold it decides by. BROKER_NATS_URLS is
	// the hub's servers, comma separated, each refused at start, by its place in the list and
	// never its text, when it carries user info, an "@" after its host, a query or a fragment, or
	// is no URL: the service connects as its seed's user, and the URLs are written to its log;
	// BROKER_NATIVE_NATS_URLS the new servers, in the same form, a set of their own that the service
	// answers beside the hub's (the layout step natslayout.StepNative): with the same keys, entries and
	// audiences, each program in the account that the layout names for it, and sessions on native alone. The start is
	// refused where it is set without BROKER_NATS_URLS, or where an address stands in both lists, however
	// each spells it, but no check knows a second name of one server. Unset, the service answers the hub
	// alone. Nothing of this set holds up the start or the health of the broker;
	// BROKER_NATS_SEED_FILE the service's own NATS user seed, a user the hub lists as an auth
	// user; BROKER_NATS_ISSUER_SEED_FILE the account seed the hub names as its auth_callout
	// issuer, which signs every user the service admits; BROKER_NATS_XKEY_SEED_FILE the curve
	// seed the hub seals each request to. Each file is read at start and refused unless it holds
	// a seed of its kind (a user, an account, a curve key), naming the variable and never the
	// value.
	// BROKER_NATS_LEGION_PROJECTS and BROKER_NATS_LISTENER_MACHINE_IDS are required while the auth
	// service runs and read only then: distinct project keys and listener machine ids, whose
	// protected consumers every issued grant denies unless its owner keeps the call.
	// Project keys are separated by whitespace or commas.
	// Machine ids use that form for service ids, or `json=` followed by a JSON array of strings for
	// static ids with interior spaces or characters a service entry cannot carry.
	// Only json= selects JSON; a bare [ remains a legacy id.
	// Every listener, webhook-listener, dispatch and edge-listener entry's machine id must occur
	// in the machine-id list, and every proof-frontier entry's project in the project list.
	// Two ids that spell one durable, or an id that spells the CI repair reader's durable, are
	// refused. An invalid entry is refused by its list and position, and a seed split across
	// entries by its list, never with its text.
	// BROKER_NATS_WAKE_READERS is read only while the auth service runs: the space-separated names of
	// the wake readers that the wake-advisories subscriber's grant enrolls (natsgrant.WakeAdvisories).
	// Each must be a wake reader of a project of BROKER_NATS_LEGION_PROJECTS or the session watch's
	// reader (natsgrant.WakeReaders), and none may be listed twice. A wake-advisories entry of
	// BROKER_NATS_SERVICES is refused while it is unset or empty.
	// BROKER_NATS_SERVICES lists the services admitted by platform identity, as
	// whitespace-separated <kind>/<machine id or ->/<scope>=<account> entries (dispatch,
	// dispatch-listener, listener, webhook-listener, intake-receiver, broker-wake, edge-listener, daemon, measure, jsread,
	// proof-frontier, stepdown, ossv-find or ossv-find-consumers; intake-receiver takes no machine
	// id and requires *, receiving the standalone webhook receiver's grant; webhook-listener is the
	// listener that receives GitHub's webhook, the one listener whose grant publishes GitHub's lane;
	// broker-wake publishes only notifications.envoy.brokerwake.* and subscribes only
	// _INBOX_envoy._broker_wake.> (natsgrant.BrokerWake). Its entry takes no machine id and requires *.
	// Each broker account needs its own broker-wake/-/* entry. Without one, no broker wake user
	// is admitted;
	// jsread is the JetStream reader, whose grant reads every stream's and consumer's names and
	// infos and no message (natsgrant.JSRead): its entry takes no machine id and refuses -, and a
	// deployment lists one for each account its Legion pods run under. On a server with the tag
	// envoy-layout-native it signs in as jsread-<account word>, once for each account with stores
	// (natscred.ReaderUserPrefix), and elsewhere as service; proof-frontier reads only
	// the Dispatch consumers for its listed projects (natsgrant.ProofFrontier). List at most one
	// proof-frontier/-/<KEY>[,<KEY>…] entry for a Kubernetes ServiceAccount. Its scope cannot be *,
	// -, or empty;
	// stepdown is the leader step-down service, whose grant only publishes the leader
	// step-downs of ENVOY_NOTIFICATIONS and of fan-out's two stores, with those of the readers of
	// ENVOY_NOTIFICATIONS and of envoy_fanout, and subscribes its own inbox
	// (natsgrant.StepDown): its entry takes no machine id and refuses -, a deployment may list
	// more than one, each its own account, and a client asks for one with the CONNECT user
	// stepdown (natscred.StepDownUser), so its account may also hold an entry for the default
	// CONNECT user service; ossv-find is the OSS Verify
	// find-index runner, whose grant reads the info of its one durable of ENVOY_NOTIFICATIONS,
	// ossv-find-builder, pulls its messages and acknowledges them, creates no consumer and
	// subscribes its own inbox (natsgrant.OSSVFind); ossv-find-consumers is the Job that makes
	// that durable, whose grant creates or updates it and reads its info, and no other consumer,
	// and subscribes its own inbox (natsgrant.OSSVFindConsumers): a create can read every message
	// a filter subject it names admits, and deliver each to a subject of its choosing,
	// so the deployment runs that account only in the Job of its apply; each of the two takes no
	// machine id and refuses -;
	// topology, the provisioning Job that applies topology's public table, whose grant creates
	// and updates only the declared streams and their declared consumers, and updates the log (natsgrant.Topology): a
	// stream create or update carries a configuration whose source or republish can read any
	// stream of the account, so the deployment runs that account only in that Job, under an
	// account that holds no other entry for the CONNECT user service; its entry takes no machine
	// id and refuses -;
	// consumer-age, the job that measures the age of the oldest message each of ClickHouse's
	// durables has not acknowledged, whose grant reads those durables' infos and the two streams'
	// stored messages one at a time and subscribes its own inbox (natsgrant.ConsumerAge): its entry
	// takes no machine id and refuses -;
	// consumer-drill, the one job that manages the drill durable and reads the notification
	// stream (natsgrant.ConsumerDrill); its entry takes no machine id and requires *;
	// wake-advisories, the subscriber that reads the wakes of the notification stream through its own
	// pool of push consumers and watches the wake readers that BROKER_NATS_WAKE_READERS enrolls: its
	// grant creates only the consumers of its pool, each on the create subject that names its one wake
	// filter, answers their flow control, and subscribes its own inbox and, by each reader's full name,
	// the reader's acknowledgements and its MSG_TERMINATED and MAX_DELIVERIES advisories
	// (natsgrant.WakeAdvisories); its entry takes no machine id and requires *;
	// catchup-store and catchup-answer, the two logins of the read service, whose one account has an
	// entry of each: the first writes the presences (natsgrant.CatchupStore) and the second answers the
	// sessions' heartbeats (natsgrant.CatchupAnswer), each asked for by the CONNECT user of its kind's
	// name (natscred.CatchupStoreUser, natscred.CatchupAnswerUser). They take no machine id and require
	// * and either a Kubernetes ServiceAccount or an AWS role that only the tasks of the read service
	// can take on, and a release from before them refuses to start on either;
	// fanout and fanout-answer, the two logins of fan-out, whose one account has an entry of each: the
	// first reads the stores and writes the copies (natsgrant.Fanout) and the second tells Dispatch who
	// follows a topic (natsgrant.FanoutAnswer), each asked for by the CONNECT user of its kind's name
	// (natscred.FanoutUser, natscred.FanoutAnswerUser). They take no machine id, no second entry of
	// their kind and no other account than each other's, and require * and either a Kubernetes
	// ServiceAccount or an AWS role that only the tasks of fan-out can take on, and a release from
	// before them refuses to start on either;
	// capture-read, which reads stored messages and the state of ENVOY_NOTIFICATIONS and
	// its clickhouse-notifications consumer (natsgrant.CaptureRead): it takes no machine id,
	// requires * and a Kubernetes ServiceAccount, and uses the CONNECT user capture-read;
	// role-service, the role service, which takes each role send and hands it to a listener or
	// webhook-listener entry of scope * (natsgrant.RoleService, natsgrant.RolePassListener): it
	// takes no machine id, requires * and uses the CONNECT user role-service
	// (natscred.RoleServiceUser). A release from before this kind refuses to start on it, so take
	// the entry out before the auth service goes back to one. A dispatch entry sends to a role
	// and asks who holds one under its machine id (natsgrant.RoleDispatch), which two accounts of
	// one Dispatch may both name. Each listener entry calls the role service under its machine id
	// and the projects of its entry (natsgrant.RoleListener);
	// role-storage, the role service's storage identity (natsgrant.RoleStorage): it takes no
	// machine id, requires * and uses the CONNECT user role-storage (natscred.RoleStorageUser), so
	// its account may also hold the entry of the role service's other sign-in;
	// audit-read, the reader of the hub's JetStream audit events, whose grant subscribes to those
	// alone (natsgrant.AuditRead), and audit-drill and audit-drill-control, whose grants delete one
	// stream that cannot exist (natsgrant.AuditDrill, natsgrant.AuditDrillControl): each takes no
	// machine id and requires * and a Kubernetes ServiceAccount, and each drill uses the CONNECT
	// user of its kind's name;
	// connection-cut, the auth service's own login that ends connections whose right has ended, whose
	// grant lists the hub's connections and ends them (natsgrant.ConnectionCut): it takes no machine id
	// and requires * and a Kubernetes ServiceAccount, uses the CONNECT user connection-cut, and is refused
	// while the writer hold is held;
	// session-move, the tool that moves a session's mail to its other path, which also calls
	// /v1/nats/sessions with its platform token as the operator does, and whose grant writes the
	// records of moves, reads the stores that a move is decided on, asks the read service to end a
	// session's list and subscribes its own inbox (natsgrant.SessionMove): its entry takes no machine id
	// and requires *, and what runs under its account can write any session's record, so only an
	// administrator may be able to start it;
	// session-watch, theorem-session's watch, whose grant creates and reads one durable of
	// ENVOY_NOTIFICATIONS, theorem-session-watch-wake, filtered on notifications.legion.wake, reads
	// the private projects bucket and subscribes only _INBOX_envoy._session_watch.>
	// (natsgrant.SessionWatch): it takes no machine id, requires * and a Kubernetes
	// ServiceAccount, and a deployment lists one, since two readers of the one durable would each
	// take a share of the wakes;
	// operator, the deployment's one operator identity, whose grant is the writer hold's phase's
	// and whose token alone writes the hold through /v1/nats-hold, and which may also list and end
	// any person's sign-ins (/v1/person-signins) and that person's own machine logins
	// (/v1/launcher-credentials), as Dispatch does; or probe, the hold's one probe;
	// * for the kind's whole grant, - for the projects the account's exchange entry lists, which
	// operator and probe refuse, as they refuse a machine id and a second entry of their kind),
	// each account written as BROKER_API_ACCOUNTS writes one, or as the whole ARN of an AWS role
	// where BROKER_NATS_AWS_AUDIENCE is set, and, for a Kubernetes account, the
	// names of the issuers its token is taken from after it, =<issuer name>[,<issuer name>…], as a
	// BROKER_API_ACCOUNTS entry names them: an entry that names none takes the first issuer of
	// BROKER_K8S_OIDC_ISSUER alone, a token of another issuer is refused as a token of no listed
	// service, and the boot refuses the names a BROKER_API_ACCOUNTS entry may not give; every
	// entry is read once at load (ParseNATSServices), which first refuses an entry that holds an
	// nkey seed by its position, and a seed split across entries, never with its text. An edge
	// listener's entry,
	// edge-listener/<machine id>/<KEY>[,<KEY>…]=<account>[=<issuer name>[,<issuer name>…]], lists
	// in place of * or - the projects its grant is built for and GET /v1/project-repositories
	// answers that account about, whether or not the broker runs the auth service:
	// BROKER_NATS_SERVICES set alone, every entry an edge listener's, starts no auth service and
	// needs no NATS audience, and any other
	// kind of entry needs the URLs and seeds. An edge listener's account needs the issuer its
	// identity token comes from, as a BROKER_API_ACCOUNTS entry of its kind does:
	// BROKER_K8S_OIDC_ISSUER for a Kubernetes account, BROKER_GOOGLE_OIDC_AUDIENCE for a google:
	// one, which counts as that audience's Google caller; an entry without its issuer refuses the
	// start, naming the entry. The auth service answers an edge listener's connection with
	// natsgrant.Edge for the projects its entry lists. BROKER_NATS_K8S_AUDIENCE is the audience a
	// service's projected Kubernetes token must carry, verified against the issuer of
	// BROKER_K8S_OIDC_ISSUER that the token names, which it needs; it is refused at start, naming
	// it and BROKER_K8S_OIDC_ISSUER, when it equals the URL of an issuer that setting names, a
	// trailing / on either aside, since the Kubernetes API server takes a token whose audience is
	// its issuer. BROKER_NATS_GOOGLE_AUDIENCE is the audience a service's
	// Google identity token must carry, verified against BROKER_GOOGLE_OIDC_ISSUER, and
	// BROKER_NATS_AWS_AUDIENCE the audience an AWS role's token must carry, verified against
	// BROKER_AWS_OIDC_ISSUER; while the auth
	// service runs, a service entry, an edge listener's included, whose kind of token has no
	// audience is refused at start naming it. A session presents its broker access token and
	// needs neither.
	// BROKER_NATS_ACCOUNT is the hub account every client the service admits is placed in, the
	// operator and the hold's probe included, the audience of each user it answers: $G, the global
	// account, when unset, where a hub whose configuration names no account keeps every user; a hub
	// that keeps JetStream in an account of its own names the account its clients sit in, never the
	// account JetStream sits in (JETSTREAM, which is refused), and must declare it before the
	// broker names it, since a hub refuses every client placed in an account it does not have. Any
	// value but $G or one subject token of at most 64 letters, digits, '_' and '-' that holds no
	// nkey seed in any spelling refuses the start, naming the setting and never the value
	// (ParseNATSAccount). BROKER_NATS_CLICKHOUSE_ISSUER is the public key of the account key that
	// signs ClickHouse's NATS user JWTs, whose seed the deployment holds: the service admits a JWT
	// it signed, presented as the password of the CONNECT user clickhouse (natscred.ClickHouseUser),
	// with ClickHouse's grant (natsgrant.ClickHouse) in the account BROKER_NATS_ACCOUNT names, until
	// the JWT's expiry, at most 30 days after its issue, or 900 seconds after the hub's request,
	// whichever comes first (natsgrant.CalloutUserLife). Changing the setting ends no connection
	// already admitted, and from then every JWT the old key signed is refused, the reader's
	// included: once the reader connects again or restarts, it is refused until a JWT the new key
	// signed is in its Secret. To revoke a leaked JWT or the old key, take both steps. First, set
	// the new key and have the deployment's job that mints the reader's JWTs write one the new key
	// signed to the reader's Secret at once and restart the reader. Second, end the old JWT's live
	// connections, each of which stays open until its user expires, at most 900 seconds after the
	// hub's request and no later than that JWT's expiry, unless the hub's servers restart
	// in turn or the connection is kicked (nats-server's $SYS.REQ.SERVER.<id>.KICK); a connection
	// ended either way connects again and is refused unless it presents a JWT the new key signed.
	// Any value but an account public key, or the public key of BROKER_NATS_ISSUER_SEED_FILE's
	// seed, refuses the start, naming the setting and never the value (ParseNATSClickHouseIssuer,
	// natscallout Start); unset, no JWT is admitted. Without BROKER_NATS_URLS the broker runs no
	// auth service, and it refuses to start where a seed file, one of the three audiences,
	// BROKER_NATS_ACCOUNT, BROKER_NATS_CLICKHOUSE_ISSUER or an entry of BROKER_NATS_SERVICES that is
	// no edge listener's is set. BROKER_NATS_HOLD_READ, true or
	// false, default false, is whether the auth service reads the writer hold's row from the
	// broker's Postgres at every decision: false, it never reads it and decides as if the row held
	// released; true, the broker refuses to start without an operator entry in
	// BROKER_NATS_SERVICES and without BROKER_NATS_HOLD_SIGNING_KEYS, and starts with no row,
	// refusing every client but the operator and the connection-cut login until a row that verifies is
	// written.
	// BROKER_NATS_STREAMS_OPERATOR_MADE, true or false, default false, is whether the auth service
	// answers every client but the operator and the topology service without a stream create, update,
	// delete or restore (natsgrant.ForCallout), except that the two audit drills keep the delete of
	// audit/drill, a stream that cannot exist: false, every client is answered its kind's grant
	// whole, stream calls included, so a program that makes its own streams keeps the calls its start
	// sends; true, only the operator and the topology Job, which keeps the create and update of the
	// topology table's streams by name and the update of the log (natsgrant.Topology), make or
	// change a stream, and only the operator removes one, but for topology.LeftoverStream, which the
	// Job may, for a hub whose every other program beside the auth service starts with
	// ENVOY_STREAMS_OPERATOR_MADE=1 and only reads its streams, so it is set true only after each of
	// them does and the hub holds every store they need: the operator's grant holds those calls only
	// while the writer hold is held.
	// BROKER_NATS_HOLD_SIGNING_KEYS is the operator's Ed25519 public keys, a list for rotation,
	// parted by whitespace or commas, each the unpadded base64url of its 32 bytes and refused by its
	// place in the list, never its text: every write of the /v1/nats-hold routes must be signed by
	// one of them, and so must every row the auth service reads. It is the one list a hold record
	// and a records-only copy (internal/bus/kvrecords) verify against: the operator signs only with
	// the newest key and destroys the old private key at a rotation, since the broker takes any
	// write a listed key signs. A record whose key leaves the list reads as unknown, and a journal
	// that does then refuses every released restore; the log and the journals are kept, and no route
	// deletes them, so a retired key stays in the list, verify-only, until the hand repair deletes
	// every stored hold row, record, log entry, record delete and cutover row it signed. Each
	// signature names its key's id (signedrecord.KeyID), which such a refusal names;
	// infra/README.md gives the rotation's steps, the read of what a key signed, and the hand repair
	// (its step 4). BROKER_NATS_HOLD_POOL_SIZE is the connections of the hold read's own Postgres
	// pool, which it uses rather than the broker's, so a slow hold read takes no connection a secret
	// request waits on. BROKER_NATS_PATH_POOL_SIZE is the same for the reads of the sessions' mail
	// paths and for their lists of projects.
	//
	// BROKER_NATS_SERVER_NAMES is the name of every server of the hub, and of no other, parted by commas,
	// each as the server reports its server_name. The cut of a connection whose right has ended needs it and
	// a connection-cut entry in BROKER_NATS_SERVICES, and the broker refuses to start with one of the two
	// alone. With both, it also needs NATS_SERVICE_TOKEN_FILE, the file with the pod's own token for the
	// audience of BROKER_NATS_K8S_AUDIENCE, by which the broker signs in at the hub to list and end
	// connections. Without both, no connection is cut, the operator can end no pod and no account, and the
	// start says so in one log line.
	// BROKER_NATIVE_NATS_SERVER_NAMES is the same for the servers of BROKER_NATIVE_NATS_URLS, and the broker
	// refuses to start with it where that setting or BROKER_NATS_SERVER_NAMES is unset, or with a name that
	// stands in both lists. With it, connections are cut on both sets and a cut is done once each server of
	// both has answered. Without it, the new servers are not asked, what today's answer finishes no cut, and
	// the start says so.
	//
	// BROKER_NATS_LOGIN_DATABASE_URL is the Postgres database of the login's own tables
	// (internal/cipher/logindb): the writer hold, the sessions' mail paths, their lists of projects and
	// the key of the connections' labels. It signs in as BROKER_DATABASE_URL does, and its tables stand in the one
	// schema that its search_path names, or in public. Unset, they stand in the broker's own database.
	// The broker starts also while this database is away. Until the broker has read it once, the hub
	// admits the operator alone. The rows of one database do not follow to the other when the setting
	// changes.
	//
	// The last five are the sessions' mail paths (internal/cipher/sessionpath), legacy and native. Each
	// session's path is stored, and no setting changes a stored one. BROKER_NATS_SESSION_PROFILES is
	// legacy, the default; legacy,native, with which the stack offers native; or restore, while the
	// paths are set again after a restore of the login's database: no session is admitted, no token
	// names a path, and the operator may set each session's path whatever is stored.
	// BROKER_NATS_NATIVE_SESSIONS is session ids parted by spaces, at most 256, that the offer holds for
	// alone; empty, it holds for every session. Neither holds for an id that native cannot name
	// (native.ValidNativeSessionID). BROKER_NATS_NEW_SESSION_PATH, legacy by default or
	// native, is the path of a new session whose program can run it. BROKER_NATS_NATIVE_INSTALL is one
	// line with the versions of the programs that can run native, which the listener tells the owner of
	// an older one. The broker refuses to start where native is offered and it has no install line,
	// where new sessions get native and it is not offered to every session, and where session ids are
	// named and native is not offered; with restore, only a value that is wrong on its own is refused.
	// A broker without BROKER_NATS_URLS takes the first four too, for the tokens that it gives out: each copy
	// that gives out tokens needs the same four values, since a new session's token names a path before
	// the hub has stored one.
	//
	// BROKER_NATS_PATHS_LET_IN is the paths on which sessions get in at the servers of BROKER_NATS_URLS:
	// legacy,native, the default, or legacy. The path that a session's token was told counts, so a program
	// too old for native keeps its two subscribes there. It changes no stored path and no offer, and the
	// servers of BROKER_NATIVE_NATS_URLS let in native alone whatever it holds. The broker refuses to
	// start where it leaves out legacy, and where native is offered and no servers let it in. A broker
	// without BROKER_NATS_URLS lets nobody in, and takes it only to refuse a wrong value.
	NATS NATSCallout
	// BROKER_NATS_HOLD_READERS: comma-separated google:<service-account-email> entries admitted
	// only on literal GET /v1/nats-hold. Empty or unset admits none. Every entry uses the
	// provider's account rules; malformed, duplicate and non-Google entries refuse startup.
	// Needs BROKER_GOOGLE_OIDC_AUDIENCE; a verified email token for that audience reads only a
	// verified hold row, never records, cutovers, writes, another broker API or a NATS service.
	NATSHoldReaders []identity.Account
	// BROKER_LEASE_SECONDS: an enrollment's lease. A session renews it while it runs; one whose
	// lease runs out is no longer enrolled and its calls are refused. Time while no broker was
	// serving is not counted against it: a lease that ran out then stays live until a broker serves
	// again, which gives it that time back. A gap of up to three BROKER_SWEEP_SECONDS still counts
	// as a broker serving and is not given back, so a lease must outlive such a gap and the retries
	// its renewer then takes to renew, counting each renewal the outage refuses as failing at
	// whatever instant costs the renewer most, up to the 30-second client timeout: 91 s at a
	// sweep of 1 or 5 seconds, 105 s at 10, 225 s at 30 and 360 s at 60. The broker refuses a
	// shorter pair at boot and names the shortest lease that survives that sweep.
	LeaseSeconds int
	// BROKER_TEST_SECOND: how long one second of the broker's lease and sweep lasts in a test, from
	// 1ms to 1s (Config.TimeUnit). Unset, it is 0 and a second is a second. It scales
	// BROKER_LEASE_SECONDS, BROKER_SWEEP_SECONDS (the sweeper's interval, and the serving clock's
	// beat and its not-serving threshold) and the bound of the boot's read of the OAuth provider
	// secret, ten units. A lease in the test unit is not held to the floor BROKER_LEASE_SECONDS is
	// held to, which walks production's renewers and their 30-second client timeout, only to
	// BROKER_LEASE_SECONDS > leasetime.NotServingSweeps * BROKER_SWEEP_SECONDS. For tests alone:
	// every ordinary build of the broker refuses it (cmd/cipherd), and so does a broker in a
	// cluster (KUBERNETES_SERVICE_HOST set) or on a store that is no development store.
	TestSecond time.Duration
	// BROKER_TEST_GIVE_UP: an RFC 3339 absolute instant, or none for no added deadline.
	// Test-issuer, API and judge IO use this give-up instead of their product bounds; earlier
	// caller, judge-run, Dispatch-phase and assignee parents remain authoritative.
	// Unset preserves product bounds. Token, proof, grant and hold lifetimes keep their own clocks.
	// For tests alone: every ordinary build and non-development store refuses it, as does a
	// cluster unless the existing test-only cluster link permits it.
	// A diagnostic's declared/default registered backend admits only that process, without
	// opening a store. Unset imposes no store requirement and preserves ordinary in-pod use.
	TestGiveUp clock.Deadline
	// BROKER_SESSION_CARRY_SECONDS: how long what a session holds — its grants and its pending
	// requests — waits on the enrollment of a box the session has left, for the next enrollment of
	// that session name under the same principal, or under an account BROKER_SESSION_ACCOUNT_PAIRS
	// pairs with it whose pod a login of the same account enrols, to take it. An enrollment that
	// ends while it holds either is left dormant instead of having them revoked
	// (enroll.endEnrollment), and the sweep ends it for good once this long has passed since it
	// went dormant (enroll.Service.EndCarried).
	//
	// 12 hours is requests.DefaultGrantLifetime, the life the broker already gives a grant whose
	// request named none, so the default carry never outlives the grant it carries; and it is what
	// an overnight approval takes, a request filed in the morning, the box replaced an hour later
	// and the approval granted later that day. 0 turns the carry off: the next sweep ends every
	// dormant enrollment it finds, which is what every end did before the carry. The maximum is
	// one day, because a dormant enrollment holds a grant no session is proving and the approval
	// behind it was given for one day's work: past a day the person who approved yesterday has not
	// approved today, and the session asking again is the right outcome.
	SessionCarrySeconds int
	// BROKER_PROOF_SKEW_SECONDS: how far the issue time of a signed proof or request object may
	// differ from the broker's clock.
	ProofSkewSeconds int
	// BROKER_ACCESS_TOKEN_SECONDS: how long an access token the broker's OAuth provider issues
	// lasts, a machine login's and an exchanged one's alike. A caller renews within it rather
	// than holding one token for a whole run, so it trades how often every caller renews against
	// how long a revoked credential's last token stays spendable.
	AccessTokenSeconds int
	// BROKER_LAUNCHER_CREDENTIAL_SECONDS: how long a machine login lasts without a refresh. An
	// approval mints its credential for this long, and each refresh moves its expiry to this long
	// from then; past it the machine logs in again, with a new key, a new code and a new approval.
	LauncherCredentialSeconds int
	// BROKER_SWEEP_SECONDS: how often the broker ends the enrollments whose lease lapsed and expires
	// the pending requests and machine logins nobody decided in time. It is also how often a serving
	// broker records that it serves: a gap of more than three sweeps between two such records is
	// time no broker was serving, which the broker gives back to every lease still running when the
	// gap began. A shorter gap is given back to nobody, so a long sweep demands a long
	// BROKER_LEASE_SECONDS.
	SweepSeconds int
	// BROKER_DRAIN_SECONDS: how long the broker goes on serving after SIGTERM while answering
	// GET /healthz with 503, so Kubernetes has stopped sending it new requests before it stops
	// accepting them. It is configuration rather than a compiled constant because the right value
	// is the cluster's EndpointSlice propagation time — how long a pod the control plane has
	// marked for deletion keeps receiving traffic — which lives in the deployment's own
	// repository, not this one, and must be tunable there without a new image. Removal from a
	// Service's EndpointSlice starts when the pod's deletion timestamp appears, concurrently with
	// the kubelet beginning termination, so what the drain must outlast is that propagation and
	// not a readiness probe's periodSeconds × failureThreshold, which no longer stands between
	// the pod and the endpoint controller by then; 5 seconds is what this repository's own
	// Dispatch deployment sizes its preStop wait at, for the same reason. 0 is for a local run or
	// a dev stack, where nothing propagates and the wait is pure delay.
	DrainSeconds int
	// BROKER_TRUSTED_PROXY_HEADER: the request header (e.g. X-Forwarded-For) whose last entry, on
	// its last line, the machine-login and secret-reread rate limiters take as the caller's
	// address. Unset, they use the connection's own address, which is right only when nothing
	// proxies the broker. Set it only when every request passes through your own reverse proxy,
	// which appends that entry; otherwise a caller can forge the header and pick its own rate-limit
	// bucket. The last line is read because a proxy that folds the lines into one, appends to the
	// last line, or adds a line of its own leaves its entry at the end of the last line, after any
	// line the client sent. A proxy that appends to the first line and passes a later line the
	// client sent would leave the client's text last, so the setting assumes the proxy is not of
	// that kind; one that sends a single line never is. The broker's edge (BROKER_EDGE_LISTEN_ADDR)
	// does not read it: its
	// buckets key on the second-to-last entry of its one X-Forwarded-For line, the one its load
	// balancer appends for the client.
	TrustedProxyHeader string
}

const (
	signInIssuerSetting       = "BROKER_SIGNIN_ISSUER"
	signInClientIDSetting     = "BROKER_SIGNIN_CLIENT_ID"
	signInClientSecretSetting = "BROKER_SIGNIN_CLIENT_SECRET_FILE"
	signInDomainSetting       = "BROKER_SIGNIN_DOMAIN"
)

var SignInSettings = []string{signInIssuerSetting, signInClientIDSetting, signInClientSecretSetting, signInDomainSetting}

const (
	signInSwitchSetting = "BROKER_SIGNIN"
	signInOffValue      = "off"
)

const (
	dispatchSignInSetting = "BROKER_DISPATCH_SIGNIN"
	dispatchSignInOnValue = "on"
)

var signInOffRefuses = append(slices.Clone(SignInSettings), "BROKER_SIGNIN_SESSION_SECONDS", "BROKER_SIGNIN_DEVICE_AUDIENCE", workspaceDomainsSetting)

var caPoolName = regexp.MustCompile(`^projects/[^/\s]+/locations/[^/\s]+/caPools/[^/\s]+$`)

const (
	judgeModelURLSetting             = "BROKER_JUDGE_MODEL_URL"
	judgeModelSetting                = "BROKER_JUDGE_MODEL"
	judgeModelAudienceSetting        = "BROKER_JUDGE_MODEL_AUDIENCE"
	judgeDispatchURLSetting          = "BROKER_JUDGE_DISPATCH_URL"
	judgeDispatchExchangeFileSetting = "BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE"
	judgeDispatchCheckSetting        = "BROKER_JUDGE_DISPATCH_CHECK"
	judgeModelProtocolSetting        = "BROKER_JUDGE_MODEL_PROTOCOL"
	judgeModelAccountSetting         = "BROKER_JUDGE_MODEL_ACCOUNT"
)

// JudgeSettings are the required model settings, which are all-or-none.
var JudgeSettings = []string{judgeModelURLSetting, judgeModelSetting, judgeModelAudienceSetting}

type JudgeDispatchSettings struct {
	JudgeDispatchURL               string
	JudgeDispatchExchangeTokenFile string
}

// JudgeDispatchCheck names the public issue and answered ask read by the startup check.
type JudgeDispatchCheck struct {
	Issue string
	Ask   string
}

// ValidJudgeDispatchCheckIDs reports whether issue is a Dispatch key and ask is a nonzero canonical UUID.
func ValidJudgeDispatchCheckIDs(issue, ask string) bool {
	if issue == "" || record.IssueKeyInReason(issue) != issue {
		return false
	}
	id, err := uuid.Parse(ask)
	return err == nil && id != uuid.Nil && id.String() == ask
}

// LoadJudgeDispatch reads the settings shared by the broker and its read-only diagnostic.
func LoadJudgeDispatch(getenv func(string) string) (JudgeDispatchSettings, error) {
	cfg := JudgeDispatchSettings{
		JudgeDispatchURL:               strings.TrimRight(strings.TrimSpace(getenv(judgeDispatchURLSetting)), "/"),
		JudgeDispatchExchangeTokenFile: strings.TrimSpace(getenv(judgeDispatchExchangeFileSetting)),
	}
	switch {
	case cfg.JudgeDispatchURL == "" && cfg.JudgeDispatchExchangeTokenFile == "":
		return cfg, nil
	case cfg.JudgeDispatchURL == "" || cfg.JudgeDispatchExchangeTokenFile == "":
		return JudgeDispatchSettings{}, fmt.Errorf("set both %s and %s to read Dispatch from the broker", judgeDispatchURLSetting, judgeDispatchExchangeFileSetting)
	}
	if err := httpURLSetting(judgeDispatchURLSetting, cfg.JudgeDispatchURL); err != nil {
		return JudgeDispatchSettings{}, err
	}
	return cfg, nil
}

var judgeModelProtocols = []string{"anthropic-messages", "openai-responses", "openai-chat", "azure-anthropic"}

const noUIToken = "the broker's approval routes take the calling service's own Kubernetes ServiceAccount token, verified against the issuer of BROKER_K8S_OIDC_ISSUER that the token names, so list that account in BROKER_API_ACCOUNTS instead of sharing a bearer with Dispatch's server"

const noDispatchCredential = "the broker opens no Dispatch ask and issues nothing in Dispatch; its judge and assignee lookup read with a broker-issued token at BROKER_JUDGE_DISPATCH_URL, and its project access and repository readers use their own projected tokens (BROKER_PROJECT_ACCESS_TOKEN_FILE and BROKER_PROJECT_REPOSITORIES_TOKEN_FILE)"

const noDatabasePassword = "the broker substitutes no password into BROKER_DATABASE_URL: on Amazon RDS it signs in by IAM token (https://cybermonklabs.github.io/legion/broker/operate/#signing-in-to-rds-by-iam-token), and any other database's password goes in the URL itself"

const noRulesFile = "the broker reads each secret's owner and tier from the secret's own tags under BROKER_SECRETS_PREFIX; the profiles a caller asks for, and where each one's value may go, are BROKER_PROFILES_FILE, and no variable names any other rules file"

const noGrantCap = "a request's --ttl chooses a shorter grant lifetime, otherwise its grant lasts 12 hours, or until the requesting session ends for a secret tagged default-grant=session"

const noMintTargets = "the broker no longer reads one list of mint targets; each secret's type tag names the minter it is served by"

var removedVars = []struct{ name, reason string }{
	{"BROKER_DISPATCH_URL", noDispatchCredential},
	{"BROKER_DISPATCH_TOKEN", noDispatchCredential},
	{"BROKER_DISPATCH_TOKEN_FILE", noDispatchCredential},
	{"BROKER_DISPATCH_PROJECT", noDispatchCredential},
	{"BROKER_ASK_POLL_SECONDS", noDispatchCredential},
	{"BROKER_UI_ORIGIN", "a person approves on the broker's own page, signed in to the broker (BROKER_SIGNIN_*), so the broker checks no WebAuthn origin"},
	{"BROKER_UI_TOKEN", noUIToken},
	{"BROKER_UI_TOKEN_FILE", noUIToken},
	{"BROKER_DATABASE_PASSWORD", noDatabasePassword},
	{"BROKER_RULES_FILE", noRulesFile},
	{"BROKER_RULES_S3_URI", noRulesFile},
	{"BROKER_RULES_RELOAD_SECONDS", noRulesFile},
	{"BROKER_MAX_GRANT_SECONDS", noGrantCap},
	{"BROKER_MINT_TARGETS", noMintTargets},
	{"BROKER_SIGNIN_CLIENT_SECRET", "the broker reads its sign-in client's secret only from the file BROKER_SIGNIN_CLIENT_SECRET_FILE names, so the secret is never in its environment"},
	{"BROKER_ENVOY_TOKEN", noSharedEnvoyBearer},
	{"BROKER_ENVOY_TOKEN_FILE", noSharedEnvoyBearer},
	{"BROKER_AIRLOCK_RULES_FILE", "replaced by BROKER_PROFILES_FILE"},
	{"BROKER_FAKE_SECRETS_FILE", "the memory store replaced the fake secrets file: set BROKER_SECRETS_STORE=memory and BROKER_MEMORY_SECRETS_FILE to the file, whose secrets drop kms_key_id"},
	{"BROKER_LEASE_TEST_SECONDS", "its place is BROKER_TEST_SECOND, which only the dedicated test broker takes; a local stack's broker is an ordinary build, so it runs on BROKER_LEASE_SECONDS and the floor that setting is held to"},
}

var ignoredVars = []struct{ name, reason string }{
	{"BROKER_EXCHANGE_ISSUE_CREATE_ACCOUNTS", "replaced by BROKER_EXCHANGE_ISSUE_CREATE_PODS, <account>=<pod name> pairs: an account listed in the old setting holds no issue-create"},
	{"BROKER_SESSION_MOVE_LEGACY_ACCOUNT", "replaced by BROKER_LEGACY_SESSION_MOVE_ACCOUNT, whose take of a legacy session name also ends the legacy account's tokens under it; a release that reads the old name moves the name and leaves those tokens live, so no release reads both. Until the new name is set, no legacy session name moves"},
}

type NATSCallout struct {
	URLs, NativeURLs                       []string
	SeedFile, IssuerSeedFile, XKeySeedFile string
	Protected                              *natsgrant.ProtectedConsumers
	Services                               []NATSService
	WakeReaders                            []string
	K8sAudience, GoogleAudience            string
	HoldRead                               bool
	StreamsOperatorMade                    bool
	HoldSigningKeys                        []ed25519.PublicKey
	HoldPoolSize, PathPoolSize             int
	Account                                string
	ClickHouseIssuer                       string
	ServerNames, NativeServerNames         []string
	ServiceTokenFile                       string
	SessionPaths                           NATSSessionPaths
	PathsLetIn                             []sessionpath.Path
	LoginDatabaseURL                       string
	LoginDatabaseIAM                       bool
}

func (n NATSCallout) Enabled() bool { return len(n.URLs) > 0 }

const noSharedEnvoyBearer = "set BROKER_ENVOY_ACCOUNT_TOKEN_FILE to the broker's own projected ServiceAccount token instead: the listener admits the account it names, and a bearer the broker shared with every other caller of the listener is no longer read"

type serviceAccountEntry struct{ service, subject, issuerNames, text string }

func parseServiceAccounts(setting, value string, namesIssuers bool) ([]serviceAccountEntry, error) {
	var entries []serviceAccountEntry
	seen := map[string]string{}
	entryForm := func(text string) error {
		return fmt.Errorf("%s must be <service>=%s entries, each service lowercase letters, digits and hyphens, at most 64, not %s, got %q", setting, boot.PodAccountForm(), policy.OwnerShared, text)
	}
	for _, text := range strings.Fields(value) {
		head, names := text, ""
		if namesIssuers {
			var named bool
			if head, names, named = cutIssuerNames(text); !named {
				return nil, entryForm(text)
			}
		}
		service, subject, ok := strings.Cut(head, "=")
		if !ok || !record.ValidService(service) || service == policy.OwnerShared {
			return nil, entryForm(text)
		}
		if service == podperson.LoginService {
			return nil, fmt.Errorf("%s names the service %q, got %q: it is the login service of every person's pod, which no setting may name, so a secret never names it as its owner and no launcher logs in as it; name another service", setting, service, text)
		}
		if _, err := boot.ParseServiceAccount(setting, text, subject); err != nil {
			if errors.Is(err, boot.ErrAccountForm) {
				return nil, entryForm(text)
			}
			return nil, err
		}
		if err := bindOnce(seen, setting, subject, service); err != nil {
			return nil, err
		}
		entries = append(entries, serviceAccountEntry{service: service, subject: subject, issuerNames: names, text: text})
	}
	return entries, nil
}

func serviceLogins(identities boot.Settings, entries []serviceAccountEntry) (map[string]enroll.ServiceLogin, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	const setting = "BROKER_SERVICE_LOGINS"
	logins := make(map[string]enroll.ServiceLogin, len(entries))
	for _, entry := range entries {
		account, err := boot.ParseAccount(setting, entry.text, entry.subject)
		if err != nil {
			return nil, err
		}
		issuers, err := identities.EntryIssuers(account, setting, entry.text, entry.issuerNames)
		if err != nil {
			return nil, err
		}
		logins[entry.subject] = enroll.ServiceLogin{Service: entry.service, Issuers: issuers}
	}
	return logins, nil
}

func cutIssuerNames(text string) (head, names string, ok bool) {
	fields := strings.SplitN(text, "=", 3)
	switch {
	case len(fields) < 3:
		return text, "", true
	case fields[2] == "":
		return text, "", false
	}
	return fields[0] + "=" + fields[1], fields[2], true
}

func servicesByAccount(entries []serviceAccountEntry) map[string]string {
	if len(entries) == 0 {
		return nil
	}
	byAccount := make(map[string]string, len(entries))
	for _, entry := range entries {
		byAccount[entry.subject] = entry.service
	}
	return byAccount
}

func parseServiceEnrollers(setting, value string, logins, services map[string]string) (map[string][]string, error) {
	entries := strings.Fields(value)
	if len(entries) == 0 {
		return nil, nil
	}
	loginServices := make(map[string]bool, len(logins))
	for _, service := range logins {
		loginServices[service] = true
	}
	podServices := make(map[string]bool, len(services))
	for _, service := range services {
		podServices[service] = true
	}
	enrollers := make(map[string][]string)
	for _, text := range entries {
		enroller, pod, ok := strings.Cut(text, "=")
		if !ok || !record.ValidService(enroller) || !record.ValidService(pod) {
			return nil, fmt.Errorf("%s must be <enroller service>=<pod service> entries, each service lowercase letters, digits and hyphens, at most 64, got %q", setting, text)
		}
		if !loginServices[enroller] {
			return nil, fmt.Errorf("%s names the enroller service %q, got %q, but no BROKER_SERVICE_LOGINS entry logs in as it; an enroller is a service a launcher logs in as with its own token", setting, enroller, text)
		}
		if !podServices[pod] {
			return nil, fmt.Errorf("%s names the pod service %q, got %q, but no BROKER_SERVICES entry binds an account to it; an enroller enrols the pods of an account BROKER_SERVICES binds", setting, pod, text)
		}
		if !slices.Contains(enrollers[enroller], pod) {
			enrollers[enroller] = append(enrollers[enroller], pod)
		}
	}
	return enrollers, nil
}

func bindOnce(seen map[string]string, setting, account, service string) error {
	if other, twice := seen[account]; twice {
		if other == service {
			return fmt.Errorf("%s names the service account %s twice for %q; each account proves one service, so name it once", setting, account, service)
		}
		return fmt.Errorf("%s names the service account %s for both %q and %q; each account proves one service, so name it once", setting, account, other, service)
	}
	seen[account] = service
	return nil
}

// parsePodRegistrars reads setting's whitespace-separated <registrar account>=<pod account>
// pairs. The registrar is a Kubernetes service account (boot.ParseServiceAccount). The pod is one
// too, or an account of a provider whose workloads are instances an issuer names, such as
// oidc:<issuer name>:<account claim value>, which that provider reads against its own settings
// (boot.Settings.ParseRegisteredPodAccount): an account of an issuer it lists, which an entry of
// its accounts lists. It refuses, naming setting and the pair, a pair not of that form, either
// side those readers refuse, and a pair given twice.
func parsePodRegistrars(identities boot.Settings, setting, value string) (api.PodRegistrars, error) {
	var registrars api.PodRegistrars
	for _, text := range strings.Fields(value) {
		registrar, pod, _ := strings.Cut(text, "=")
		if strings.Count(text, "=") != 1 {
			return nil, fmt.Errorf("%s must be <registrar account>=<pod account> entries, each account %s, got %q", setting, boot.PodAccountForm(), text)
		}
		sides := []string{registrar, pod}
		if _, claimed, err := identities.ParseRegisteredPodAccount(setting, text, pod); claimed {
			if err != nil {
				return nil, err
			}
			sides = sides[:1]
		}
		for _, side := range sides {
			if _, err := boot.ParseServiceAccount(setting, text, side); err != nil {
				if errors.Is(err, boot.ErrAccountForm) {
					return nil, fmt.Errorf("%s must be <registrar account>=<pod account> entries, each account %s, got %q", setting, boot.PodAccountForm(), text)
				}
				return nil, err
			}
		}
		if registrars.Lists(registrar, pod) {
			return nil, fmt.Errorf("%s names the pair %q twice; name each pair once", setting, text)
		}
		if registrars == nil {
			registrars = api.PodRegistrars{}
		}
		registrars[api.PodRegistrar{Registrar: registrar, Pod: pod}] = struct{}{}
	}
	return registrars, nil
}

// Older brokers cannot use these pairs for service enrollment or pod registration because
// the pairs are absent from both legacy settings.
func (cfg *Config) readRestrictedPodServices(value string) error {
	const setting = "BROKER_RESTRICTED_POD_SERVICES"
	entries := strings.Fields(value)
	if len(entries) == 0 {
		return nil
	}
	singleIssuer, err := cfg.Identity.SingleIssuerPodAccounts()
	if err != nil {
		return err
	}
	cfg.PodEnrollmentRegistrars = make(map[string]string, len(entries))
	for _, text := range entries {
		if strings.Count(text, "=") != 2 {
			return fmt.Errorf("%s must be service=pod account=registrar account entries, got %q", setting, text)
		}
		last := strings.LastIndexByte(text, '=')
		service, err := parseServiceAccounts(setting, text[:last], false)
		if err != nil {
			return err
		}
		entry, registrar := service[0], text[last+1:]
		if _, err := boot.ParseServiceAccount(setting, text, registrar); err != nil {
			return err
		}
		if cfg.PodEnrollmentRegistrars[entry.subject] != "" {
			return fmt.Errorf("%s names %s twice", setting, entry.subject)
		}
		if _, exists := cfg.ServicesByAccount[entry.subject]; exists {
			return fmt.Errorf("%s: %s is already bound by BROKER_SERVICES", setting, entry.subject)
		}
		if !slices.Contains(cfg.PolicyConfiguration.RegisteredServices, entry.service) {
			return fmt.Errorf("%s: %s must name an existing service, got %q", setting, entry.subject, entry.service)
		}
		for pair := range cfg.PodRegistrars {
			if pair.Pod == entry.subject {
				return fmt.Errorf("%s: %s is already named by BROKER_POD_REGISTRARS", setting, entry.subject)
			}
		}
		if registrar == entry.subject || cfg.ServiceLogins[registrar].Service != entry.service {
			return fmt.Errorf("%s: %s needs one registrar distinct from the pod account and logged in as %s", setting, entry.subject, entry.service)
		}
		if !singleIssuer[entry.subject] {
			return fmt.Errorf("%s: %s needs an exchange entry that names exactly one pod issuer", setting, entry.subject)
		}
		if cfg.ServicesByAccount == nil {
			cfg.ServicesByAccount = map[string]string{}
		}
		cfg.PodEnrollmentRegistrars[entry.subject] = registrar
		cfg.ServicesByAccount[entry.subject] = entry.service
		if cfg.PodRegistrars == nil {
			cfg.PodRegistrars = api.PodRegistrars{}
		}
		cfg.PodRegistrars[api.PodRegistrar{Registrar: registrar, Pod: entry.subject}] = struct{}{}
	}
	return nil
}

// parsePaneRegistrars reads setting's whitespace-separated accounts, BROKER_PANE_REGISTRARS, each
// as boot.ParseAccount reads a caller's account, and refuses, naming setting and the entry, an
// account of no form this build reads. An account given twice is listed once, in the place it was
// first given. No entries answer nil, as an unset setting does.
func parsePaneRegistrars(setting, value string) ([]identity.Account, error) {
	var registrars []identity.Account
	for _, text := range strings.Fields(value) {
		account, err := boot.ParseAccount(setting, text, text)
		if errors.Is(err, boot.ErrAccountForm) {
			return nil, fmt.Errorf("%s must be accounts, each %s, got %q", setting, strings.Join(boot.AccountForms(), " or "), text)
		}
		if err != nil {
			return nil, err
		}
		if !slices.Contains(registrars, account) {
			registrars = append(registrars, account)
		}
	}
	return registrars, nil
}

func parseSessionAccountPairs(setting, value string) ([][2]string, error) {
	var pairs [][2]string
	seen := map[[2]string]string{}
	for _, text := range strings.Fields(value) {
		a, b, ok := strings.Cut(text, "=")
		if !ok || a == "" || b == "" || strings.Contains(b, "=") {
			return nil, fmt.Errorf("%s must be <account>=<account> entries, two system:serviceaccount:<namespace>:<name> accounts joined by one =, got %q", setting, text)
		}
		for _, account := range []string{a, b} {
			if err := podAccountRefusal(setting, text, account); err != nil {
				return nil, err
			}
		}
		if a == b {
			return nil, fmt.Errorf("%s pairs an account with itself, got %q: a pair is two accounts, each taking the session names the other holds, so name two", setting, text)
		}
		key := [2]string{min(a, b), max(a, b)}
		if first, twice := seen[key]; twice {
			return nil, fmt.Errorf("%s gives the pair %q again as %q: a pair works both ways, so give it once", setting, first, text)
		}
		seen[key] = text
		pairs = append(pairs, [2]string{a, b})
	}
	return pairs, nil
}

func parseSessionHandovers(setting, value string) ([]oauthstore.SessionHandover, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal([]byte(value), &entries); err != nil || value[0] != '[' {
		return nil, fmt.Errorf("%s must be a JSON list of objects with the string fields session, from, to and, for a pod's account, registrar", setting)
	}
	handovers := make([]oauthstore.SessionHandover, 0, len(entries))
	seen := make(map[string]int, len(entries))
	for i, raw := range entries {
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err != nil {
			return nil, fmt.Errorf("%s entry %d is not valid JSON: %w", setting, i+1, err)
		}
		text := compact.String()
		where := fmt.Sprintf("%s entry %d (%s)", setting, i+1, text)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
			return nil, fmt.Errorf("%s must be an object with the string fields session, from, to and, for a pod's account, registrar", where)
		}
		for _, field := range slices.Sorted(maps.Keys(fields)) {
			switch field {
			case "session", "from", "to", "registrar":
			default:
				return nil, fmt.Errorf("%s has an unknown field %q", where, field)
			}
		}
		var handover oauthstore.SessionHandover
		for _, field := range []struct {
			name     string
			dest     *string
			optional bool
		}{
			{"session", &handover.Session, false}, {"from", &handover.From, false},
			{"to", &handover.To, false}, {"registrar", &handover.Registrar, true},
		} {
			raw, present := fields[field.name]
			if !present && field.optional {
				continue
			}
			if !present {
				return nil, fmt.Errorf("%s is missing the field %q", where, field.name)
			}
			var value *string
			if err := json.Unmarshal(raw, &value); err != nil || value == nil {
				return nil, fmt.Errorf("%s field %q must be a JSON string", where, field.name)
			}
			if strings.TrimSpace(*value) == "" {
				return nil, fmt.Errorf("%s field %q must not be empty or blank", where, field.name)
			}
			*field.dest = *value
		}
		if person, toPerson := strings.CutPrefix(handover.To, "person:"); toPerson {
			if canonical := record.CanonicalLogin(person); person != canonical || !strings.Contains(person, "@") {
				return nil, fmt.Errorf("%s field \"to\" must name a person as person:<login>, with the login lowercased and trimmed (%q)", where, "person:"+canonical)
			}
			if handover.Registrar != "" {
				return nil, fmt.Errorf("%s hands the session name to a person and names a registrar; a handover to a person names none, since the person's own claim takes the name", where)
			}
			if handover.From == handover.To {
				return nil, fmt.Errorf("%s hands the session name from a principal to itself", where)
			}
		} else {
			if handover.Registrar == "" {
				return nil, fmt.Errorf("%s is missing the field %q, which a handover to a pod's account names", where, "registrar")
			}
			if _, err := boot.ParsePodPrincipal(where, text, handover.To); err != nil {
				return nil, err
			}
			if _, err := boot.ParseServiceAccount(where, text, handover.Registrar); err != nil {
				return nil, err
			}
		}
		if !exchange.ValidSession(handover.Session) {
			return nil, fmt.Errorf("%s: %s", where, exchange.SessionRule)
		}
		if exchange.DaemonNamed(handover.Session) {
			return nil, fmt.Errorf("%s names a session %s", where, exchange.DaemonSessionRule)
		}
		if first, twice := seen[handover.Session]; twice {
			return nil, fmt.Errorf("%s names session %q twice, first in entry %d; declare each session once", where, handover.Session, first)
		}
		seen[handover.Session] = i + 1
		handovers = append(handovers, handover)
	}
	return handovers, nil
}

func parseServiceAccountSecrets(setting, value string) (map[string]string, error) {
	var bindings map[string]string
	for _, text := range strings.Fields(value) {
		name, account, ok := strings.Cut(text, "=")
		if !ok {
			return nil, fmt.Errorf("%s must be <SECRET NAME>=<account email> entries, such as GCP_ADMIN=gcp-admin@example-project.iam.gserviceaccount.com, got %q", setting, text)
		}
		if _, err := policy.NameToSlug(name); err != nil {
			return nil, fmt.Errorf("%s names the secret %q, which is %w, got %q: write the name a session asks for, such as GCP_ADMIN, not the secret's store id or its slug", setting, name, err, text)
		}
		if !secrets.ValidServiceAccountEmail(account) {
			return nil, fmt.Errorf("%s must bind each secret to a user-managed Google service account, <account id>@<project id>.iam.gserviceaccount.com in lowercase, which is the only address the minter impersonates, got %q", setting, text)
		}
		if oidc.IsGoogleServiceAgent(account) {
			return nil, fmt.Errorf("%s names a Google-managed service agent, got %q: Google's own services run as it and the broker must not be able to impersonate one; bind the secret to a user-managed account of your own", setting, text)
		}
		if bound, twice := bindings[name]; twice {
			return nil, fmt.Errorf("%s names the secret %s twice, bound already to %s, got %q; each secret is bound to one account, so name it once", setting, name, bound, text)
		}
		if bindings == nil {
			bindings = map[string]string{}
		}
		bindings[name] = account
	}
	return bindings, nil
}

var slackChainKeyName = regexp.MustCompile(`^projects/[^/]+/locations/[^/]+/keyRings/[^/]+/cryptoKeys/[^/]+$`)

func parseKMSAppSecrets(setting, value string) (map[string]string, error) {
	var bindings map[string]string
	for _, text := range strings.Fields(value) {
		name, version, ok := strings.Cut(text, "=")
		if !ok {
			return nil, fmt.Errorf("%s must be <SECRET NAME>=<Cloud KMS key version> entries, such as github.legion=projects/<project>/locations/<location>/keyRings/<key ring>/cryptoKeys/<key>/cryptoKeyVersions/<number>, got %q", setting, text)
		}
		if _, err := policy.NameToSlug(name); err != nil {
			return nil, fmt.Errorf("%s names the secret %q, which is %w, got %q: write the name a session asks for, such as github.legion, not the secret's store id or its slug", setting, name, err, text)
		}
		if !secrets.ValidKMSKeyVersion(version) {
			return nil, fmt.Errorf("%s must bind each secret to a Cloud KMS key version's full name, projects/<project>/locations/<location>/keyRings/<key ring>/cryptoKeys/<key>/cryptoKeyVersions/<number>, got %q", setting, text)
		}
		if bound, twice := bindings[name]; twice {
			return nil, fmt.Errorf("%s names the secret %s twice, bound already to %s, got %q; each secret is bound to one key version, so name it once", setting, name, bound, text)
		}
		if bindings == nil {
			bindings = map[string]string{}
		}
		bindings[name] = version
	}
	return bindings, nil
}

func parseTailscaleFederationSecret(setting, value string) (secrets.TailscaleBinding, error) {
	if value == "" {
		return secrets.TailscaleBinding{}, nil
	}
	name, clientID, ok := strings.Cut(value, "=")
	if !ok {
		return secrets.TailscaleBinding{}, fmt.Errorf("%s must be one <SECRET NAME>=<client id> pair, such as TAILNET_READ_TOKEN=exampleCNTRL-exampleCNTRL", setting)
	}
	if _, err := policy.NameToSlug(name); err != nil {
		return secrets.TailscaleBinding{}, fmt.Errorf("%s must be one <SECRET NAME>=<client id> pair, and its left side, which is not printed, is %w: write the stored secret's name as a session would ask for it, such as TAILNET_READ_TOKEN, not its store id or its slug", setting, err)
	}
	if !secrets.ValidTailscaleClientID(clientID) {
		return secrets.TailscaleBinding{}, fmt.Errorf("%s must bind %s to the client id of one Tailscale federated identity, letters, digits and '-', and no tskey- key", setting, name)
	}
	return secrets.TailscaleBinding{Secret: name, ClientID: clientID}, nil
}

func scopeAppRepositories(accounts map[identity.Account]api.Account, setting, value string) error {
	scoped := map[identity.Account]bool{}
	for _, text := range strings.Fields(value) {
		named, list, ok := strings.Cut(text, "=")
		if !ok {
			return fmt.Errorf("%s must be <account>=<owner>/<repository>[,…] entries, each repository owner/name or owner/*, such as system:serviceaccount:legion-acme:legion-daemon=acme/widgets,acme/*, got %q", setting, text)
		}
		account, err := ParseAccount(setting, text, named)
		if err != nil {
			return err
		}
		entry, listed := accounts[account]
		if !listed {
			return fmt.Errorf("%s names the account %s, which BROKER_API_ACCOUNTS does not list, got %q", setting, named, text)
		}
		if len(api.AppOperationsOf(entry.Name)) == 0 {
			return fmt.Errorf("%s names the account %s, whose caller %s makes no App operation, got %q", setting, named, entry.Name, text)
		}
		if scoped[account] {
			return fmt.Errorf("%s names the account %s twice, got %q; give each account one list", setting, named, text)
		}
		patterns := strings.Split(list, ",")
		for _, pattern := range patterns {
			if !appops.ValidRepositoryPattern(pattern) {
				return fmt.Errorf("%s must give each repository as owner/name or owner/*, a GitHub login and a repository's name, got %q in %q", setting, pattern, text)
			}
		}
		scoped[account] = true
		entry.Repositories = patterns
		accounts[account] = entry
	}
	return nil
}

func parseAppOperations(setting, value string) (map[string]appops.Binding, error) {
	var bindings map[string]appops.Binding
	for _, text := range strings.Fields(value) {
		caller, bound, ok := strings.Cut(text, "=")
		source, appID, named := strings.Cut(bound, ":")
		if !ok || !named {
			return nil, fmt.Errorf("%s must be <caller>=<SECRET NAME>:<App id> entries, such as dispatch=WIDGETS_APP:123456, got %q", setting, text)
		}
		if _, known := api.AccountFor(caller); !known {
			return nil, fmt.Errorf("%s names the caller %q, which this broker does not know, got %q: its callers are %s", setting, caller, text, strings.Join(api.KnownCallers(), ", "))
		}
		if len(api.AppOperationsOf(caller)) == 0 {
			return nil, fmt.Errorf("%s names the caller %q, which makes no App operation, got %q", setting, caller, text)
		}
		if _, err := policy.NameToSlug(source); err != nil {
			return nil, fmt.Errorf("%s names the secret %q, which is %w, got %q: write the agent-secret name of the github-app or github-app-kms secret, such as WIDGETS_APP", setting, source, err, text)
		}
		if appID == "" || strings.ContainsFunc(appID, func(r rune) bool { return r < '0' || r > '9' }) {
			return nil, fmt.Errorf("%s must give each caller's App id as a run of digits, got %q", setting, text)
		}
		if earlier, twice := bindings[caller]; twice {
			return nil, fmt.Errorf("%s names the caller %s twice, bound already to %s:%s, got %q; each caller makes its operations as one App, so name it once", setting, caller, earlier.Source, earlier.AppID, text)
		}
		if bindings == nil {
			bindings = map[string]appops.Binding{}
		}
		bindings[caller] = appops.Binding{Source: source, AppID: appID}
	}
	return bindings, nil
}

type apiAccountEntry struct {
	caller  string
	account identity.Account
	issuers []string
	text    string
}

func parseAPIAccounts(setting, value string, identities boot.Settings) ([]apiAccountEntry, error) {
	var entries []apiAccountEntry
	seen := map[string]string{}
	for _, text := range strings.Fields(value) {
		head, names, named := cutIssuerNames(text)
		caller, account, ok := strings.Cut(head, "=")
		if !ok || !named || !record.ValidService(caller) {
			return nil, apiAccountForm(setting, text)
		}
		parsed, err := ParseAccount(setting, text, account)
		if errors.Is(err, boot.ErrAccountForm) {
			return nil, apiAccountForm(setting, text)
		}
		if err != nil {
			return nil, err
		}
		entry := apiAccountEntry{caller: caller, account: parsed, text: text}
		if entry.issuers, err = identities.EntryIssuers(parsed, setting, text, names); err != nil {
			return nil, err
		}
		if other, twice := seen[parsed.Address]; twice {
			if other == caller {
				return nil, fmt.Errorf("%s names the account %s twice for %q; each account calls as one caller, so name it once", setting, parsed.Address, caller)
			}
			return nil, fmt.Errorf("%s names the account %s for both %q and %q; each account calls as one caller, so name it once", setting, parsed.Address, other, caller)
		}
		seen[parsed.Address] = caller
		entries = append(entries, entry)
	}
	return entries, nil
}

const requesterPlacementsSetting = "BROKER_REQUESTER_PLACEMENTS"

func (cfg *Config) loadRequesterPlacements(raw string) error {
	entries := strings.Fields(raw)
	if len(entries) == 0 {
		return nil
	}
	cfg.BoxRequesterRoles = map[identity.Account]string{}
	cfg.PodRequesterRoles = map[[2]string]string{}
	form := func() error {
		return fmt.Errorf("%s takes space-separated role=box=account or role=pod=issuer-url=service-account-subject entries", requesterPlacementsSetting)
	}
	for _, entry := range entries {
		parts := strings.SplitN(entry, "=", 3)
		if len(parts) != 3 || !policy.ValidRequesterRole(parts[0]) {
			return form()
		}
		role, kind, address := parts[0], parts[1], parts[2]
		switch kind {
		case "box":
			if err := google.AccountRefusal(requesterPlacementsSetting, entry, address); err != nil {
				return err
			}
			account := identity.Account{Kind: google.Kind, Address: address}
			if _, duplicate := cfg.BoxRequesterRoles[account]; duplicate {
				return fmt.Errorf("%s gives one box account more than one mapping", requesterPlacementsSetting)
			}
			cfg.BoxRequesterRoles[account] = role
		case "pod":
			separator := strings.LastIndexByte(address, '=')
			if separator < 0 {
				return form()
			}
			issuer, subject := address[:separator], address[separator+1:]
			if err := httpURLSetting(requesterPlacementsSetting, issuer); err != nil {
				return err
			}
			if err := oidc.IssuerRefusal(requesterPlacementsSetting, issuer); err != nil {
				return err
			}
			if _, err := boot.ParseServiceAccount(requesterPlacementsSetting, entry, subject); err != nil {
				return err
			}
			pair := [2]string{issuer, subject}
			if _, duplicate := cfg.PodRequesterRoles[pair]; duplicate {
				return fmt.Errorf("%s gives one Pod issuer and subject pair more than one mapping", requesterPlacementsSetting)
			}
			cfg.PodRequesterRoles[pair] = role
		default:
			return form()
		}
	}
	return nil
}

func ParseAccount(setting, text, account string) (identity.Account, error) {
	return boot.ParseAccount(setting, text, account)
}

func apiAccountForm(setting, text string) error {
	var forms []string
	for _, form := range boot.AccountForms() {
		forms = append(forms, "<caller>="+form)
	}
	return fmt.Errorf("%s must be %s entries, each caller lowercase letters, digits and hyphens, at most 64, got %q", setting, strings.Join(forms, " or "), text)
}

const NATSAuthReaderWord = "nats"

func NATSAuthReader() identity.Account { return identity.Account{Kind: "nats", Address: "auth"} }

func parseIntrospectors(setting, value string, identities boot.Settings, callers map[identity.Account]api.Account) (map[identity.Account][]identity.Account, error) {
	var bindings map[identity.Account][]identity.Account
	for _, text := range strings.Fields(value) {
		head, list, ok := strings.Cut(text, "=")
		if !ok || list == "" {
			return nil, introspectorsForm(setting, text)
		}
		account, err := introspectorAccount(setting, text, head)
		if err != nil {
			return nil, err
		}
		if len(identities.Mentions(account)) == 0 {
			return nil, fmt.Errorf("%s binds the tokens of %s, which no exchange entry lists, got %q: name the account of a BROKER_EXCHANGE_ACCOUNTS, BROKER_EXCHANGE_READ_ACCOUNTS, BROKER_EXCHANGE_JOB_ACCOUNTS, BROKER_VM_EXCHANGE_ACCOUNTS or BROKER_VM_EXCHANGE_JOB_ACCOUNTS entry", setting, head, text)
		}
		if _, twice := bindings[account]; twice {
			return nil, fmt.Errorf("%s binds the tokens of %s twice, got %q again; name it once, with every account that reads its tokens back", setting, head, text)
		}
		var readers []identity.Account
		for _, name := range strings.Split(list, ",") {
			if name == "" {
				return nil, introspectorsForm(setting, text)
			}
			var reader identity.Account
			if name == NATSAuthReaderWord {
				reader = NATSAuthReader()
			} else {
				reader, err = introspectorAccount(setting, text, name)
				if err != nil {
					return nil, err
				}
				caller, listed := callers[reader]
				if !listed {
					return nil, fmt.Errorf("%s binds the tokens of %s to %s, which BROKER_API_ACCOUNTS does not list, got %q: only a listed caller reads a token back, so list it there or name a listed one", setting, head, name, text)
				}
				if !caller.ReadsTokensBack() {
					return nil, fmt.Errorf("%s binds the tokens of %s to %s, which BROKER_API_ACCOUNTS lists as the caller %q, and that caller reads no token back, got %q: name a dispatch, listener or token-reader caller", setting, head, name, caller.Name, text)
				}
			}
			if slices.Contains(readers, reader) {
				return nil, fmt.Errorf("%s names %s twice for the tokens of %s, got %q; name each account once", setting, name, head, text)
			}
			readers = append(readers, reader)
		}
		if bindings == nil {
			bindings = map[identity.Account][]identity.Account{}
		}
		bindings[account] = readers
	}
	return bindings, nil
}

func introspectorAccount(setting, text, account string) (identity.Account, error) {
	parsed, err := ParseAccount(setting, text, account)
	if errors.Is(err, boot.ErrAccountForm) {
		return identity.Account{}, introspectorsForm(setting, text)
	}
	return parsed, err
}

func introspectorsForm(setting, text string) error {
	return fmt.Errorf("%s must be <account>=<API account>[,<API account>…] entries, each account written as BROKER_API_ACCOUNTS writes one (%s), got %q", setting, strings.Join(boot.AccountForms(), " or "), text)
}

func podAccountRefusal(setting, text, account string) error {
	_, err := boot.ParsePodAccount(setting, text, account)
	return err
}

func parsePodOperators(setting, value string) (map[string]string, error) {
	var people map[string]string
	for _, text := range strings.Fields(value) {
		person, account, ok := strings.Cut(text, "=")
		if !ok {
			return nil, fmt.Errorf("%s must be <email>=system:serviceaccount:<namespace>:<name> entries, such as ada@example.com=system:serviceaccount:example-ns:ada, got %q", setting, text)
		}
		if record.CanonicalLogin(person) != person || !policy.ValidPersonOwner(person) {
			return nil, fmt.Errorf("%s must name each person by their email in lower case, as they sign in, such as ada@example.com, got %q", setting, text)
		}
		if err := podAccountRefusal(setting, text, account); err != nil {
			return nil, err
		}
		if _, twice := people[account]; twice {
			return nil, fmt.Errorf("%s names the service account %s twice, got %q again; one account acts for one person, so name it once", setting, account, text)
		}
		if people == nil {
			people = map[string]string{}
		}
		people[account] = person
	}
	return people, nil
}

var personDomainPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

func parsePersonContainers(containers, domain string, pods bool) ([]policy.ContainerKind, string, error) {
	kinds, err := policy.ParseContainerKinds("BROKER_PERSON_CONTAINERS", containers)
	if err != nil {
		return nil, "", err
	}
	domain = strings.TrimSpace(domain)
	switch {
	case len(kinds) > 0 && domain == "":
		return nil, "", errors.New("BROKER_PERSON_CONTAINERS needs BROKER_PERSON_DOMAIN: the domain whose people own the containers, since a container's name holds only the part of a person's email before its @")
	case pods && domain == "":
		return nil, "", fmt.Errorf("%s needs BROKER_PERSON_DOMAIN: a pod's %s label names the part of its person's email before its @, of that domain", podperson.RosterSetting, podperson.OwnerLabel)
	case len(kinds) == 0 && !pods && domain != "":
		return nil, "", fmt.Errorf("BROKER_PERSON_DOMAIN is set and neither BROKER_PERSON_CONTAINERS declares a kind nor %s names a namespace: the broker writes no person's container and serves no person's pod without one, so set one of them or unset the domain", podperson.RosterSetting)
	case domain != "" && !personDomainPattern.MatchString(domain):
		return nil, "", fmt.Errorf("BROKER_PERSON_DOMAIN must be one lowercase domain name, such as example.com, got %q", domain)
	}
	return kinds, domain, nil
}

func parsePersonPods(cfg *Config, getenv func(string) string) error {
	const (
		issuerSetting  = "BROKER_PERSON_POD_ISSUER"
		apiSetting     = "BROKER_PERSON_POD_API"
		accountSetting = "BROKER_PERSON_POD_ACCOUNT"
	)
	rosters, err := podperson.ParseRosters(getenv(podperson.RosterSetting))
	if err != nil {
		return err
	}
	const attestedSetting = "BROKER_PERSON_POD_ATTESTED_AFTER"
	for entry := range strings.FieldsSeq(getenv("BROKER_PERSON_POD_ATTESTED_AFTER")) {
		namespace, stamp, ok := strings.Cut(entry, "=")
		if !ok || rosters[namespace] == "" {
			return fmt.Errorf("%s entry %q must name a namespace in %s with namespace=RFC3339", attestedSetting, entry, podperson.RosterSetting)
		}
		cutoff, err := time.Parse(time.RFC3339, stamp)
		if err != nil || cutoff.IsZero() {
			return fmt.Errorf("%s needs an RFC3339 cutoff for %s, got %q", attestedSetting, namespace, stamp)
		}
		if _, duplicate := cfg.PersonPodAttestedAfter[namespace]; duplicate {
			return fmt.Errorf("%s names %s more than once", attestedSetting, namespace)
		}
		if cfg.PersonPodAttestedAfter == nil {
			cfg.PersonPodAttestedAfter = make(map[string]time.Time)
		}
		cfg.PersonPodAttestedAfter[namespace] = cutoff
	}
	issuer := strings.TrimSpace(getenv(issuerSetting))
	api := strings.TrimSpace(getenv(apiSetting))
	account := strings.TrimSpace(getenv(accountSetting))
	if len(rosters) == 0 {
		for _, set := range []struct{ name, value string }{{issuerSetting, issuer}, {apiSetting, api}, {accountSetting, account}} {
			if set.value != "" {
				return fmt.Errorf("%s is set and %s names no namespace: it serves a person's pods alone, so set both or neither", set.name, podperson.RosterSetting)
			}
		}
		return nil
	}
	for _, need := range []struct{ name, value string }{
		{issuerSetting, issuer}, {apiSetting, api}, {accountSetting, account}, {"BROKER_DIRECTORY_ACCOUNT", cfg.DirectoryAccount},
	} {
		if need.value == "" {
			return fmt.Errorf("%s needs %s: the broker reads a person's pod from its cluster's API server as its own account, at the issuer that cluster signs with, and admits its person only through the roster group the directory account reads", podperson.RosterSetting, need.name)
		}
	}
	if strings.Contains(issuer, ",") {
		return fmt.Errorf("%s must name one issuer of BROKER_K8S_OIDC_ISSUER, got %q", issuerSetting, issuer)
	}
	if _, err := cfg.Identity.PodEntryIssuers(issuerSetting, issuer, issuer); err != nil {
		return err
	}
	if parsed, err := url.Parse(api); err != nil || !signInIssuerOK(api) || strings.TrimRight(parsed.Path, "/") != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("%s must be an absolute https URL with no path, or http to a loopback host", apiSetting)
	}
	switch {
	case !secrets.ValidServiceAccountEmail(account):
		return fmt.Errorf("%s must name one user-managed Google service account, <account id>@<project id>.iam.gserviceaccount.com in lowercase, got %q", accountSetting, account)
	case oidc.IsGoogleServiceAgent(account):
		return fmt.Errorf("%s names a Google-managed service agent, got %q: Google's own services run as it and the broker must not be able to mint its token; name a user-managed account of your own", accountSetting, account)
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.PolicyConfiguration.ServiceAccounts)) {
		if cfg.PolicyConfiguration.ServiceAccounts[name] == account {
			return fmt.Errorf("%s names %s, which BROKER_SERVICE_ACCOUNT_SECRETS binds to the secret %s: a grant of that secret would release the token the broker reads every person's pod with; name an account no secret binds", accountSetting, account, name)
		}
	}
	cfg.PersonRosters, cfg.PersonPodIssuer, cfg.PersonPodAPI, cfg.PersonPodAccount = rosters, issuer, strings.TrimRight(api, "/"), account
	return nil
}

func mappedAccountRefusal(cfg *Config) error {
	const setting = "BROKER_POD_OPERATORS"
	if len(cfg.PodOperators) == 0 {
		return nil
	}
	services := make(map[string]bool, len(cfg.ServicesByAccount))
	for _, service := range cfg.ServicesByAccount {
		services[service] = true
	}
	providerServices := make(map[string]bool)
	for _, service := range cfg.Identity.Services() {
		providerServices[service] = true
	}
	entries := readAccountEntries(cfg)
	for _, account := range slices.Sorted(maps.Keys(cfg.PodOperators)) {
		person := cfg.PodOperators[account]
		podAccount, err := boot.ParseAccount(setting, account+"="+person, account)
		if err != nil {
			return err
		}
		login, listed := cfg.ServiceLogins[account]
		if !listed {
			return fmt.Errorf("%s maps the service account %s to %s, and BROKER_SERVICE_LOGINS does not name it; a mapped account logs in with its own token under a login service of the person's own, so add <service>=%s to BROKER_SERVICE_LOGINS", setting, account, person, account)
		}
		if services[login.Service] {
			return fmt.Errorf("%s maps the service account %s to %s, and BROKER_SERVICES names its login service %q (BROKER_SERVICE_LOGINS); a secret could then name that service as its owner, and a person's login service must grant nothing by itself, so log the account in under a service BROKER_SERVICES does not name", setting, account, person, login.Service)
		}
		if bound, binds := cfg.ServicesByAccount[account]; binds {
			return fmt.Errorf("%s maps the service account %s to %s, and BROKER_SERVICES binds it to the service %q; a launcher logged in as that service would enrol the person's pods as its own workers, with that service's secrets, so take the account out of BROKER_SERVICES or out of %s", setting, account, person, bound, setting)
		}
		if providerServices[login.Service] {
			return fmt.Errorf("%s maps the service account %s to %s, and BROKER_VM_SERVICES names its login service %q (BROKER_SERVICE_LOGINS); the broker registers that setting's services as owners a secret may name, as it does BROKER_SERVICES', and a person's login service must grant nothing by itself, so log the account in under a service BROKER_VM_SERVICES does not name", setting, account, person, login.Service)
		}
		for _, mention := range cfg.Identity.Mentions(podAccount) {
			switch {
			case mention.ReadOnly:
				return fmt.Errorf("%s maps the service account %s to %s, and %s names it as a reader of the service %q; the exchange would mint the person's pod a read-only token that names that service and no person, so take the account out of %s or out of %s", setting, account, person, mention.Variable, mention.Service, mention.Variable, setting)
			case mention.Job.Listed():
				return fmt.Errorf("%s maps the service account %s to %s, and %s names it as a job's account for the projects %s; the exchange would mint the person's pod a job's token that names the account as its service and no person, so take the account out of %s or out of %s", setting, account, person, mention.Variable, mention.Job, mention.Variable, setting)
			case mention.Person == "":
				return fmt.Errorf("%s maps the service account %s to %s, and %s lists it with no person, so its tokens act as the account itself; one account acts for one person or for none, so name the person in %s or take the account out of one of them", setting, account, person, mention.Variable, mention.Variable)
			case record.CanonicalLogin(mention.Person) != record.CanonicalLogin(person):
				return fmt.Errorf("%s maps the service account %s to %s, and %s maps it to %s; one account acts for one person, so map it to the same person in both settings or take it out of one of them", setting, account, person, mention.Variable, mention.Person)
			}
		}
		if entry, registers := entries.registrars[account]; registers {
			return fmt.Errorf("%s maps the service account %s to %s, and the BROKER_POD_REGISTRARS entry %q names it as a registrar; a registrar chooses the session names that the pods it registers exchange under, and each name stays bound to the registrar's account for good, so take the account out of BROKER_POD_REGISTRARS as a registrar or out of %s", setting, account, person, entry, setting)
		}
		if caller, calls := cfg.APIAccounts[podAccount]; calls {
			return fmt.Errorf("%s maps the service account %s to %s, and BROKER_API_ACCOUNTS names it as the caller %q; that caller's routes act on the caller's word, and the approval relays take the deciding person's name from it, so take the account out of BROKER_API_ACCOUNTS or out of %s", setting, account, person, caller.Name, setting)
		}
		if quoted, names := entries.nats[podAccount]; names {
			answered := "that service"
			if len(quoted) > 1 {
				answered = "each of those services"
			}
			return fmt.Errorf("%s maps the service account %s to %s, and %s; the person's pod would be answered as %s, by the NATS auth service with its NATS grant and, for an edge-listener entry, also by GET /v1/project-repositories, so take the account out of BROKER_NATS_SERVICES or out of %s", setting, account, person, natsEntriesNaming(quoted), answered, setting)
		}
		if pair, paired := entries.pairs[account]; paired {
			return fmt.Errorf("%s maps the service account %s to %s, and the BROKER_SESSION_ACCOUNT_PAIRS pair %q names it; a pair lets either account take the session names the other holds, so the session names the token exchange binds for the person's account and for the other account would cross, and a person's account shares no session name with another account, so take the account out of the pair or out of %s", setting, account, person, pair, setting)
		}
		if handover, named := entries.handovers[account]; named {
			return fmt.Errorf("%s maps the service account %s to %s, and the BROKER_SESSION_HANDOVERS entry for the session %q %s; a person's account shares no session name with another principal, so take the account out of the handover or out of %s", setting, account, person, handover.session, handover.direction, setting)
		}
	}
	return nil
}

type accountEntries struct {
	nats                   map[identity.Account][]string
	pairs                  map[string]string
	registrars, registered map[string]string
	handovers              map[string]handoverNaming
}

type handoverNaming struct {
	session, direction string
}

func readAccountEntries(cfg *Config) accountEntries {
	entries := accountEntries{
		nats:       make(map[identity.Account][]string, len(cfg.NATS.Services)),
		pairs:      make(map[string]string, 2*len(cfg.SessionAccountPairs)),
		registrars: make(map[string]string, len(cfg.PodRegistrars)),
		registered: make(map[string]string, len(cfg.PodRegistrars)),
		handovers:  make(map[string]handoverNaming, len(cfg.SessionHandovers)),
	}
	for _, entry := range cfg.NATS.Services {
		entries.nats[entry.Account] = append(entries.nats[entry.Account], strconv.Quote(entry.Text))
	}
	for _, pair := range cfg.SessionAccountPairs {
		for _, side := range pair {
			if _, named := entries.pairs[side]; !named {
				entries.pairs[side] = pair[0] + "=" + pair[1]
			}
		}
	}
	byRegistrar := func(a, b api.PodRegistrar) int {
		return cmp.Or(strings.Compare(a.Registrar, b.Registrar), strings.Compare(a.Pod, b.Pod))
	}
	for _, pair := range slices.SortedFunc(maps.Keys(cfg.PodRegistrars), byRegistrar) {
		entry := pair.Registrar + "=" + pair.Pod
		if _, named := entries.registrars[pair.Registrar]; !named {
			entries.registrars[pair.Registrar] = entry
		}
		if _, named := entries.registered[pair.Pod]; !named {
			entries.registered[pair.Pod] = entry
		}
	}
	for _, handover := range cfg.SessionHandovers {
		to, _ := boot.ParsePodPrincipal("BROKER_SESSION_HANDOVERS", handover.To, handover.To)
		from, _ := boot.ParsePodPrincipal("BROKER_SESSION_HANDOVERS", handover.From, handover.From)
		if _, named := entries.handovers[to]; to != "" && !named {
			entries.handovers[to] = handoverNaming{handover.Session, "hands its session name to it"}
		}
		if _, named := entries.handovers[from]; from != "" && !named {
			entries.handovers[from] = handoverNaming{handover.Session, "takes the session name from it"}
		}
	}
	return entries
}

func natsEntriesNaming(quoted []string) string {
	if last := len(quoted) - 1; last > 0 {
		return "the BROKER_NATS_SERVICES entries " + strings.Join(quoted[:last], ", ") + " and " + quoted[last] + " name it"
	}
	return "the BROKER_NATS_SERVICES entry " + quoted[0] + " names it"
}

func personPodAccountRefusal(cfg *Config) error {
	if len(cfg.PersonRosters) == 0 {
		return nil
	}
	entries := readAccountEntries(cfg)
	for _, namespace := range slices.Sorted(maps.Keys(cfg.PersonRosters)) {
		subject := oauthwire.AccountSubjectPrefix + namespace + ":" + podperson.SessionAccount
		account, err := boot.ParseAccount(podperson.RosterSetting, namespace+"="+cfg.PersonRosters[namespace], subject)
		if err != nil {
			return err
		}
		refuse := func(setting, names, rights string) error {
			return fmt.Errorf("%s is the account every person's pod of the role namespace %q runs as (%s), and %s: every member of that role can run a pod as it, so the entry would give every member's pod %s; take the account out of %s, and run what the entry is for as an account of its own",
				subject, namespace, podperson.RosterSetting, names, rights, setting)
		}
		if caller, calls := cfg.APIAccounts[account]; calls {
			return refuse("BROKER_API_ACCOUNTS", fmt.Sprintf("BROKER_API_ACCOUNTS names it as the caller %q", caller.Name), "that caller's routes")
		}
		if mentions := cfg.Identity.Mentions(account); len(mentions) > 0 {
			switch mention := mentions[0]; {
			case mention.ReadOnly:
				return refuse(mention.Variable, fmt.Sprintf("%s names it as a reader of the service %q", mention.Variable, mention.Service), "a read-only token that names that service")
			case mention.Job.Listed():
				return refuse(mention.Variable, fmt.Sprintf("%s names it as a job's account for the projects %s", mention.Variable, mention.Job), "a job's token for those projects")
			case mention.Person == "":
				return refuse(mention.Variable, mention.Variable+" lists it with no person", "tokens that act as the account itself")
			default:
				return refuse(mention.Variable, fmt.Sprintf("%s maps it to %s", mention.Variable, mention.Person), "tokens that act for "+mention.Person)
			}
		}
		if quoted, names := entries.nats[account]; names {
			return refuse("BROKER_NATS_SERVICES", natsEntriesNaming(quoted), "the NATS grant of each service an entry names")
		}
		if entry, registers := entries.registrars[subject]; registers {
			return refuse("BROKER_POD_REGISTRARS", fmt.Sprintf("the BROKER_POD_REGISTRARS entry %q names it as a registrar", entry), "a registrar's choice of the session names the pods it registers exchange under")
		}
		if entry, registered := entries.registered[subject]; registered {
			return refuse("BROKER_POD_REGISTRARS", fmt.Sprintf("the BROKER_POD_REGISTRARS entry %q names it as the pod account", entry), "the session names that registrar registers")
		}
		if pair, paired := entries.pairs[subject]; paired {
			return refuse("BROKER_SESSION_ACCOUNT_PAIRS", fmt.Sprintf("the BROKER_SESSION_ACCOUNT_PAIRS pair %q names it", pair), "the session names the other account holds")
		}
		if handover, named := entries.handovers[subject]; named {
			return refuse("BROKER_SESSION_HANDOVERS", fmt.Sprintf("the BROKER_SESSION_HANDOVERS entry for the session %q %s", handover.session, handover.direction), "a session name shared with another principal")
		}
	}
	return nil
}

func parseAirlockTestKubernetesAddress(value string) (string, error) {
	address := strings.TrimSpace(value)
	if address == "" {
		return "", nil
	}
	if host, port, err := net.SplitHostPort(address); err != nil || host == "" || port == "" {
		return "", errors.New("BROKER_AIRLOCK_TEST_KUBERNETES_ADDRESS must be <host>:<port>, with neither empty")
	}
	return address, nil
}

func parseAirlockTestDialAllow(value string) ([]string, error) {
	const setting = "BROKER_AIRLOCK_TEST_DIAL_ALLOW"
	var allowed []string
	for _, text := range strings.Fields(value) {
		host, port, err := net.SplitHostPort(text)
		if err != nil || host == "" {
			return nil, fmt.Errorf("%s must be <host>:<port> addresses, got %q", setting, text)
		}
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return nil, fmt.Errorf("%s: %q names no port number", setting, text)
		}
		allowed = append(allowed, text)
	}
	return allowed, nil
}

func parseAirlockTestResolve(value string) (map[string]netip.Addr, map[netip.Addr]uint16, error) {
	const setting = "BROKER_AIRLOCK_TEST_RESOLVE"
	var hosts map[string]netip.Addr
	var ports map[netip.Addr]uint16
	for _, text := range strings.Fields(value) {
		host, address, ok := strings.Cut(text, "=")
		if !ok || host == "" {
			return nil, nil, fmt.Errorf("%s must be <host>=<address> entries, got %q", setting, text)
		}
		var port uint16
		addr, err := netip.ParseAddr(address)
		if err != nil {
			withPort, portErr := netip.ParseAddrPort(address)
			if portErr != nil {
				return nil, nil, fmt.Errorf("%s: %q names no IP address", setting, text)
			}
			if withPort.Port() == 0 {
				return nil, nil, fmt.Errorf("%s: %q names the port 0, which nothing listens on", setting, text)
			}
			addr, port = withPort.Addr(), withPort.Port()
		}
		if _, twice := hosts[host]; twice {
			return nil, nil, fmt.Errorf("%s names the host %s twice; a host resolves to one address here, so name it once", setting, host)
		}
		if hosts == nil {
			hosts = map[string]netip.Addr{}
		}
		addr = netaddr.Canonical(addr)
		hosts[host] = addr
		if port == 0 {
			continue
		}
		if other, named := ports[addr]; named && other != port {
			return nil, nil, fmt.Errorf("%s gives the address %s the ports %d and %d; a dial to it could not tell which one it means", setting, addr, other, port)
		}
		if ports == nil {
			ports = map[netip.Addr]uint16{}
		}
		ports[addr] = port
	}
	return hosts, ports, nil
}

func ParseAirlockClusterRanges(value string) ([]netip.Prefix, error) {
	const setting = "BROKER_AIRLOCK_CLUSTER_RANGES"
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	elements := strings.Split(value, ",")
	ranges := make([]netip.Prefix, 0, len(elements))
	for i, element := range elements {
		text := strings.TrimSpace(element)
		if text == "" {
			return nil, fmt.Errorf("%s: element %d is empty; the setting is a comma-separated list of CIDR prefixes such as 34.118.224.0/20", setting, i+1)
		}
		prefix, err := netip.ParsePrefix(text)
		if err != nil {
			return nil, fmt.Errorf("%s: element %d is not a CIDR prefix such as 34.118.224.0/20", setting, i+1)
		}
		if prefix.Addr().Is4In6() {
			return nil, fmt.Errorf("%s: element %d is an IPv4-mapped IPv6 prefix, which no address the proxy checks is ever inside; write it as an IPv4 prefix", setting, i+1)
		}
		ranges = append(ranges, prefix.Masked())
	}
	return ranges, nil
}

func (c Config) RequireAirlock(proxied []string) error {
	if len(proxied) == 0 {
		return nil
	}
	type setting struct{ name, value string }
	settings := []setting{{"BROKER_AIRLOCK_PROXY_URL", c.AirlockProxyURL}}
	if c.ProxyCAPool == "" {
		settings = append(settings,
			setting{"BROKER_AIRLOCK_CA_CERT_FILE", c.AirlockCACertFile},
			setting{"BROKER_AIRLOCK_CA_KEY_FILE", c.AirlockCAKeyFile},
		)
	}
	var missing []string
	for _, setting := range settings {
		if setting.value == "" {
			missing = append(missing, setting.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("BROKER_PROFILES_FILE declares %s, so the broker runs the airlock's proxy for them and needs %s, and BROKER_PROXY_CA_POOL or both of %s; missing %s",
			strings.Join(proxied, ", "), "BROKER_AIRLOCK_PROXY_URL", "BROKER_AIRLOCK_CA_CERT_FILE and BROKER_AIRLOCK_CA_KEY_FILE", strings.Join(missing, ", "))
	}
	return requireClusterRanges(c.AirlockClusterRanges, c.kubernetesServiceHost)
}

func (c Config) TimeUnit() time.Duration {
	return cmp.Or(c.TestSecond, time.Second)
}

func loadProxyChain(cfg *Config, margin string) error {
	margin = strings.TrimSpace(margin)
	if cfg.ProxyCAPool != "" && !caPoolName.MatchString(cfg.ProxyCAPool) {
		return fmt.Errorf("BROKER_PROXY_CA_POOL must be a pool's resource name, projects/<project>/locations/<location>/caPools/<pool>, got %q", cfg.ProxyCAPool)
	}
	for _, setting := range []struct {
		name, value string
	}{
		{"BROKER_PROXY_TEST_CA_URL", cfg.ProxyTestCAURL},
		{"BROKER_PROXY_TEST_CLOCK_OFFSET_FILE", cfg.ProxyTestClockOffsetFile},
		{"BROKER_PROXY_TEST_RENEWAL_MARGIN", margin},
		{"BROKER_INTROSPECTION_TEST_CLOCK_OFFSET_FILE", cfg.IntrospectionTestClockOffsetFile},
	} {
		if setting.value != "" && cfg.kubernetesServiceHost != "" {
			return fmt.Errorf("%s is for the broker's local stack alone and KUBERNETES_SERVICE_HOST is set, so this broker runs in a cluster; take it out", setting.name)
		}
	}
	if cfg.ProxyTestCAURL != "" {
		if cfg.ProxyCAPool == "" {
			return errors.New("BROKER_PROXY_TEST_CA_URL names where the pool's certificate requests go, and no BROKER_PROXY_CA_POOL names a pool")
		}
		if err := httpURLSetting("BROKER_PROXY_TEST_CA_URL", cfg.ProxyTestCAURL); err != nil {
			return err
		}
	}
	if margin != "" {
		if cfg.ProxyCAPool == "" {
			return errors.New("BROKER_PROXY_TEST_RENEWAL_MARGIN says when a pod asks for its next intermediate, and no BROKER_PROXY_CA_POOL names a pool it asks")
		}
		parsed, err := time.ParseDuration(margin)
		if err != nil || parsed < 0 {
			return fmt.Errorf("BROKER_PROXY_TEST_RENEWAL_MARGIN must be a Go duration of 0 or more, such as 0s or 48h, got %q", margin)
		}
		cfg.ProxyTestRenewalMargin = &parsed
	}
	return nil
}

func AirlockSubjects(rules proxyrules.Rules) []string {
	var subjects []string
	for _, k := range rules.Kinds {
		subjects = append(subjects, "kind "+k.Name)
	}
	for _, b := range rules.Names {
		if b.Inline != nil {
			subjects = append(subjects, "dpop block "+b.Name)
		}
	}
	return subjects
}

func requireClusterRanges(ranges []netip.Prefix, serviceHost string) error {
	if serviceHost == "" {
		return nil
	}
	serviceHost = strings.TrimSpace(serviceHost)
	if len(ranges) == 0 {
		return errors.New("BROKER_AIRLOCK_CLUSTER_RANGES is required: a kind or a dpop block of BROKER_PROFILES_FILE turns the airlock on and KUBERNETES_SERVICE_HOST is set, so the broker runs in a cluster, and its proxy must refuse that cluster's own Service, pod and node ranges, which only this setting names")
	}
	host, err := netip.ParseAddr(serviceHost)
	if err != nil {
		return errors.New("KUBERNETES_SERVICE_HOST is not an IP address, so the broker cannot check that BROKER_AIRLOCK_CLUSTER_RANGES holds the cluster's Service range")
	}
	host = netaddr.Canonical(host)
	named := make([]string, len(ranges))
	for i, own := range ranges {
		if own.Contains(host) {
			return nil
		}
		named[i] = own.String()
	}
	return fmt.Errorf("KUBERNETES_SERVICE_HOST %s is inside no range BROKER_AIRLOCK_CLUSTER_RANGES names (%s): the setting misses the cluster's Service range, and the airlock proxy would dial the cluster's ClusterIPs",
		host, strings.Join(named, ", "))
}

type PrivateUpstream struct {
	Host string
	URL  *url.URL
}

const privateUpstreamSetting = "BROKER_PROXY_PRIVATE_UPSTREAM"

func ParsePrivateUpstreams(value string) ([]PrivateUpstream, error) {
	var upstreams []PrivateUpstream
	for _, entry := range strings.Fields(value) {
		upstream, err := parsePrivateUpstream(entry)
		if err != nil {
			return nil, err
		}
		for _, earlier := range upstreams {
			if earlier.Host == upstream.Host {
				return nil, fmt.Errorf("%s names the host %s twice; each bound host has one private destination", privateUpstreamSetting, upstream.Host)
			}
		}
		upstreams = append(upstreams, upstream)
	}
	return upstreams, nil
}

func parsePrivateUpstream(entry string) (PrivateUpstream, error) {
	const setting = privateUpstreamSetting
	host, raw, _ := strings.Cut(entry, "=")
	if host == "" || raw == "" {
		return PrivateUpstream{}, fmt.Errorf("%s must be <host>=<url> entries, each with a host before its first = and a URL after it", setting)
	}
	if strings.ContainsAny(host, "/@") {
		return PrivateUpstream{}, fmt.Errorf("%s must be <host>=<url> entries: the text before an entry's first = holds a URL's scheme, user or path (a / or an @), so it names no host; the refusal does not repeat it, since a URL's user can be a credential", setting)
	}
	if why := rulehost.Refusal(host); why != "" {
		return PrivateUpstream{}, fmt.Errorf("%s must name a host an airlock proxy block can bind before its =, got %q, which %s", setting, host, why)
	}
	if strings.HasPrefix(host, "*.") || strings.ToLower(host) != host {
		return PrivateUpstream{}, fmt.Errorf("%s must name its host in lower case, with no \"*.\", since the proxy compares it as written with one lower-cased host, got %q", setting, host)
	}
	destination, err := url.Parse(raw)
	switch {
	case err != nil:
		return PrivateUpstream{}, fmt.Errorf("%s: the URL after its = does not parse", setting)
	case destination.User != nil:
		return PrivateUpstream{}, fmt.Errorf("%s: the URL after its = carries a user, which the proxy would never send; write the URL as a scheme and a host alone", setting)
	case destination.Scheme != "http" && destination.Scheme != "https":
		return PrivateUpstream{}, fmt.Errorf("%s: the URL after its = has the scheme %q, and it must be http or https", setting, destination.Scheme)
	case destination.Hostname() == "":
		return PrivateUpstream{}, fmt.Errorf("%s: the URL after its = names no host", setting)
	case destination.Port() != "" && !portInRange(destination.Port()):
		return PrivateUpstream{}, fmt.Errorf("%s: the URL after its = names a port outside 1 to 65535, which no dial reaches", setting)
	case destination.Path != "" && destination.Path != "/":
		return PrivateUpstream{}, fmt.Errorf("%s: the URL after its = has a path; the proxy sends each request's own path, so the URL names none but /", setting)
	case destination.RawQuery != "" || destination.ForceQuery:
		return PrivateUpstream{}, fmt.Errorf("%s: the URL after its = has a query; the proxy sends each request's own query, so the URL names none", setting)
	case destination.Fragment != "" || strings.Contains(raw, "#"):
		return PrivateUpstream{}, fmt.Errorf("%s: the URL after its = has a fragment, which no request carries; write the URL as a scheme and a host alone", setting)
	}
	return PrivateUpstream{Host: host, URL: destination}, nil
}

func portInRange(port string) bool {
	number, err := strconv.ParseUint(port, 10, 16)
	return err == nil && number != 0
}

func PrivateUpstreamDialable(upstream PrivateUpstream, dialAllow []string, clusterRanges []netip.Prefix) error {
	if upstream.URL == nil {
		return nil
	}
	host, port := upstream.URL.Hostname(), upstream.URL.Port()
	if port == "" {
		port = "80"
		if upstream.URL.Scheme == "https" {
			port = "443"
		}
	}
	if slices.Contains(dialAllow, net.JoinHostPort(host, port)) {
		return nil
	}
	addr, err := privateUpstreamAddress(upstream)
	if err != nil || !addr.IsValid() {
		return err
	}
	if why := netaddr.DestinationRefusal(addr, clusterRanges); why != "" {
		return fmt.Errorf("%s: the URL after its = names %s, %s", privateUpstreamSetting, addr, why)
	}
	return nil
}

func PrivateUpstreamRefusedOnEveryBroker(upstream PrivateUpstream) (unjudged netip.Addr, err error) {
	addr, err := privateUpstreamAddress(upstream)
	if err != nil || !addr.IsValid() {
		return netip.Addr{}, err
	}
	if why := netaddr.DestinationNever(addr); why != "" {
		return netip.Addr{}, fmt.Errorf("%s: the URL after its = names %s, %s", privateUpstreamSetting, addr, why)
	}
	if !netaddr.DestinationPrivate(addr) {
		return addr, nil
	}
	return netip.Addr{}, nil
}

func privateUpstreamAddress(upstream PrivateUpstream) (netip.Addr, error) {
	if upstream.URL == nil {
		return netip.Addr{}, nil
	}
	host := upstream.URL.Hostname()
	if name := strings.ToLower(strings.TrimSuffix(host, ".")); name == "localhost" || strings.HasSuffix(name, ".localhost") {
		return netip.Addr{}, fmt.Errorf("%s: the URL after its = names the host %s, which resolves to loopback, an address the airlock never dials", privateUpstreamSetting, host)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return netaddr.Canonical(addr), nil
	}
	return netip.Addr{}, nil
}

const profilesFileSetting = "BROKER_PROFILES_FILE"

func MintedEntryRules(rules proxyrules.Rules) error {
	for _, entry := range rules.Names {
		block := entry.Inline
		if block == nil || entry.Way != proxyrules.WayDPoP {
			continue
		}
		switch {
		case len(block.Hosts) != 1 || strings.HasPrefix(block.Hosts[0], "*."):
			return fmt.Errorf("the profile %s of %s is of kind %s and must bind one exact host and no `*.` name, since the token the broker mints for its grant goes to every host it binds; it binds %q", entry.Name, profilesFileSetting, policy.ProxyBlockKindDPoP, block.Hosts)
		case len(block.Allow) == 0:
			return fmt.Errorf("the profile %s of %s is of kind %s and must have a non-empty allow list, the one list that holds every request of its grant, and it has none", entry.Name, profilesFileSetting, policy.ProxyBlockKindDPoP)
		}
		for _, allow := range block.Allow {
			if allow.PathPrefix == "/" || allow.PathPrefix == "" && allow.PathExact == "" {
				return fmt.Errorf("the profile %s of %s is of kind %s and allows %s on the path prefix %q, which is every path of its host: each allow entry names the routes its grant needs", entry.Name, profilesFileSetting, policy.ProxyBlockKindDPoP, allow.Method, allow.PathPrefix)
			}
		}
		if headers := block.HeaderNames(); len(headers) != 1 || fold.ASCII(headers[0]) != "authorization" {
			return fmt.Errorf("the profile %s of %s is of kind %s and must be carried in the Authorization header alone, and it names the headers %q", entry.Name, profilesFileSetting, policy.ProxyBlockKindDPoP, headers)
		}
		host := fold.ASCII(block.Hosts[0])
		for _, kind := range rules.Kinds {
			if proxyrules.HostBound(kind.Hosts, host) {
				return fmt.Errorf("the kind %s of %s binds %s, the host of the profile %s of kind %s: no kind may bind a host a minted capability's token goes to, so that the minted grant's allow list holds every request there", kind.Name, profilesFileSetting, host, entry.Name, policy.ProxyBlockKindDPoP)
			}
		}
	}
	return nil
}

func ProxyMintedRules(rules proxyrules.Rules, upstreams []PrivateUpstream) error {
	if err := MintedEntryRules(rules); err != nil {
		return err
	}
	bound := map[string]bool{}
	for _, upstream := range upstreams {
		bound[upstream.Host] = false
	}
	for _, entry := range rules.Names {
		if entry.Inline == nil || entry.Way != proxyrules.WayDPoP {
			continue
		}
		host := fold.ASCII(entry.Inline.Hosts[0])
		if _, named := bound[host]; !named {
			if len(upstreams) == 0 {
				return fmt.Errorf("the profile %s of %s is of kind %s and binds %s, and %s is unset: a dpop block's host must be a private destination's, the one setting that names where its service is, so the token the broker mints goes to that service's own address and nowhere a name resolves to", entry.Name, profilesFileSetting, policy.ProxyBlockKindDPoP, host, privateUpstreamSetting)
			}
			return fmt.Errorf("the profile %s of %s is of kind %s and binds %s, which no entry of %s names: a dpop block's host must be a private destination's, so the token the broker mints goes to that service's own address and nowhere a name resolves to", entry.Name, profilesFileSetting, policy.ProxyBlockKindDPoP, host, privateUpstreamSetting)
		}
		bound[host] = true
	}
	for _, upstream := range upstreams {
		if !bound[upstream.Host] {
			return fmt.Errorf("%s names the host %s, and no profile of %s of kind %s binds it: a private destination takes the allowed requests of dpop blocks alone", privateUpstreamSetting, upstream.Host, profilesFileSetting, policy.ProxyBlockKindDPoP)
		}
	}
	return nil
}

func ResultsEntryRules(rules proxyrules.Rules, resultWorkflows bool) error {
	name := oauthwire.AirlockResultsName
	if resultWorkflows && rules.Lookup(name) == nil {
		return fmt.Errorf("BROKER_EXCHANGE_RESULT_WORKFLOWS needs the profile %s, and %s holds no profile of that name", name, profilesFileSetting)
	}
	return nil
}

func MintedEntryDigest(profileDigest string, upstream PrivateUpstream) string {
	if profileDigest == "" || upstream.URL == nil {
		return ""
	}
	sum := sha256.Sum256([]byte(profileDigest + "\n" + upstream.URL.Scheme + "://" + upstream.URL.Host))
	return hex.EncodeToString(sum[:])
}

func parseAirlockTestHost(setting, value string) (string, error) {
	host := strings.TrimSpace(value)
	if host == "" {
		return "", nil
	}
	if why := rulehost.Refusal(host); why != "" {
		return "", fmt.Errorf("%s must be a host name that an airlock rules entry can bind, got %q, which %s", setting, host, why)
	}
	if strings.HasPrefix(host, "*.") || strings.ToLower(host) != host {
		return "", fmt.Errorf("%s must be a host name in lower case, with no \"*.\", since the proxy compares it as written with one lower-cased host, got %q", setting, host)
	}
	return host, nil
}

func onOffSetting(setting, value string) (bool, error) {
	text := strings.TrimSpace(value)
	if text == "" {
		return false, nil
	}
	on, err := strconv.ParseBool(text)
	if err != nil {
		return false, fmt.Errorf("%s must be true or false, got %q", setting, text)
	}
	return on, nil
}

func parseTestDuration(name, raw string, most time.Duration) (time.Duration, error) {
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || d < time.Millisecond || d > most {
		return 0, fmt.Errorf("%s must be a Go duration between 1ms and %s, got %q", name, most, raw)
	}
	return d, nil
}

const testGiveUpInClusterOn = "on"

var testGiveUpInCluster = ""

// LoadTestGiveUp reads the test deadline without loading server or store configuration.
func LoadTestGiveUp(getenv func(string) string) (clock.Deadline, error) {
	raw := getenv("BROKER_TEST_GIVE_UP")
	if raw == "" {
		return clock.Deadline{}, nil
	}
	return parseTestGiveUp(raw, getenv("KUBERNETES_SERVICE_HOST"))
}

func parseTestGiveUp(raw, kubernetesServiceHost string) (clock.Deadline, error) {
	if kubernetesServiceHost != "" && testGiveUpInCluster != testGiveUpInClusterOn {
		return clock.Deadline{}, errors.New("BROKER_TEST_GIVE_UP is for tests alone and KUBERNETES_SERVICE_HOST is set, so this broker runs in a cluster; take it out")
	}
	giveUp, err := clock.ParseDeadline(raw)
	if err != nil {
		return clock.Deadline{}, fmt.Errorf("BROKER_TEST_GIVE_UP: %w", err)
	}
	return giveUp, nil
}

const databasePasswordPlaceholder = "${BROKER_DATABASE_PASSWORD}"

const rdsHostSuffix = ".rds.amazonaws.com"

func databaseIAM(setting, databaseURL string) (bool, error) {
	parsed, err := url.Parse(databaseURL)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		return false, nil
	}
	query := parsed.Query()
	if parsed.User.Username() == "" && query.Get("user") == "" {
		return false, nil
	}
	if _, hasPassword := parsed.User.Password(); hasPassword || query.Has("password") {
		return false, nil
	}
	var host string
	for _, named := range append(strings.Split(parsed.Host, ","), strings.Split(query.Get("host"), ",")...) {
		hostname := named
		if h, _, err := net.SplitHostPort(named); err == nil {
			hostname = h
		}
		if strings.HasSuffix(strings.ToLower(hostname), rdsHostSuffix) {
			host = hostname
			break
		}
	}
	if host == "" {
		return false, nil
	}
	refuse := func(why string) (bool, error) {
		return false, fmt.Errorf("%s signs in to %s by RDS IAM token, a password to the database for 15 minutes, so it must verify that host: name it alone, with sslmode=verify-full and an sslrootcert file (the broker image ships the RDS CA bundle at /etc/ssl/rds/global-bundle.pem); %s", setting, host, why)
	}
	conn, err := pgconn.ParseConfig(databaseURL)
	if err != nil {
		var parseErr *pgconn.ParseConfigError
		if errors.As(err, &parseErr) && errors.Unwrap(parseErr) != nil {
			err = errors.Unwrap(parseErr)
		} else {
			err = errors.New("its connection settings do not parse")
		}
		return refuse("pgx cannot read it: " + err.Error())
	}
	if conn.Password != "" {
		return false, nil
	}
	attempts := []*pgconn.FallbackConfig{{Host: conn.Host, Port: conn.Port, TLSConfig: conn.TLSConfig}}
	attempts = append(attempts, conn.Fallbacks...)
	for _, attempt := range attempts {
		if !strings.EqualFold(attempt.Host, host) {
			return refuse("it names another host too")
		}
	}
	for _, attempt := range attempts {
		if attempt.TLSConfig == nil || attempt.TLSConfig.InsecureSkipVerify || attempt.TLSConfig.ServerName != attempt.Host {
			return refuse("its sslmode is not verify-full")
		}
		if attempt.TLSConfig.RootCAs == nil {
			return refuse("it names no sslrootcert")
		}
	}
	if system, err := x509.SystemCertPool(); err == nil && conn.TLSConfig.RootCAs.Equal(system) {
		return refuse("its sslrootcert is the system trust store (sslrootcert=system), which holds no RDS CA, so every sign-in would fail")
	}
	return true, nil
}

func secondPrefixRefusal(prefix, second string) error {
	if second == "" {
		return nil
	}
	switch {
	case second == prefix:
		return fmt.Errorf("BROKER_SECRETS_SECOND_PREFIX is BROKER_SECRETS_PREFIX itself, %q: it is the other prefix of a store move, the one the move leaves or reaches, so name that one, or unset it", second)
	case strings.HasPrefix(second, prefix) || strings.HasPrefix(prefix, second):
		return fmt.Errorf("BROKER_SECRETS_SECOND_PREFIX %q and BROKER_SECRETS_PREFIX %q nest, as one starts with the other: a secret under the longer one is under both, so its source would count under either; choose two prefixes neither of which starts with the other", second, prefix)
	}
	return nil
}

func httpURLSetting(name, value string) error {
	if parsed, err := url.Parse(value); err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("%s must be an absolute http(s) URL: %q", name, redact.URL(value))
	}
	return nil
}

func databasePlaceholderNamed(setting, databaseURL string) error {
	if strings.Contains(databaseURL, databasePasswordPlaceholder) {
		return fmt.Errorf("%s names the removed %s placeholder; %s", setting, databasePasswordPlaceholder, noDatabasePassword)
	}
	return nil
}

func requiredSetting(name, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%s is required", name)
	}
	return nil
}

func LoadDatabase(getenv func(string) string) (Config, error) {
	cfg := Config{DatabaseURL: getenv("BROKER_DATABASE_URL")}
	if err := databasePlaceholderNamed("BROKER_DATABASE_URL", cfg.DatabaseURL); err != nil {
		return Config{}, err
	}
	if err := requiredSetting("BROKER_DATABASE_URL", cfg.DatabaseURL); err != nil {
		return Config{}, err
	}
	var err error
	if cfg.DatabaseIAM, err = databaseIAM("BROKER_DATABASE_URL", cfg.DatabaseURL); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

var lookupStore = backends.Lookup

func Load(getenv func(string) string) (Config, error) {
	for _, removed := range removedVars {
		if getenv(removed.name) != "" {
			return Config{}, fmt.Errorf("%s is removed; %s", removed.name, removed.reason)
		}
	}
	for _, ignored := range ignoredVars {
		if getenv(ignored.name) != "" {
			slog.Warn("broker: a removed setting is set, and the broker ignores it", "setting", ignored.name, "reason", ignored.reason)
		}
	}
	if err := databasePlaceholderNamed("BROKER_DATABASE_URL", getenv("BROKER_DATABASE_URL")); err != nil {
		return Config{}, err
	}
	policyInputs, err := LoadPolicyInputs(getenv)
	if err != nil {
		return Config{}, err
	}
	storeConfig, err := openStoreSettings(getenv, policyInputs.Secrets)
	if err != nil {
		return Config{}, err
	}
	inputs := policyInputs.Configuration
	if err := checkSignInOff(getenv, inputs.SignInOff); err != nil {
		return Config{}, err
	}
	dispatchSignIn, err := parseDispatchSignIn(getenv(dispatchSignInSetting))
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		PolicyConfiguration:              inputs,
		Secrets:                          storeConfig,
		ServicesByAccount:                policyInputs.ServicesByAccount,
		ServiceEnrollers:                 policyInputs.ServiceEnrollers,
		ListenAddr:                       orDefault(getenv("BROKER_LISTEN_ADDR"), "127.0.0.1:13380"),
		MetricsListenAddr:                orDefault(getenv("BROKER_METRICS_LISTEN_ADDR"), "127.0.0.1:13382"),
		DatabaseURL:                      getenv("BROKER_DATABASE_URL"),
		PublicURL:                        getenv("BROKER_PUBLIC_URL"),
		MachineLoginURL:                  strings.TrimSpace(getenv("BROKER_MACHINE_LOGIN_URL")),
		DispatchSignIn:                   dispatchSignIn,
		EdgeListenAddr:                   strings.TrimSpace(getenv("BROKER_EDGE_LISTEN_ADDR")),
		EdgeURL:                          strings.TrimSpace(getenv("BROKER_EDGE_URL")),
		EdgeMachineLoginURL:              strings.TrimSpace(getenv("BROKER_EDGE_MACHINE_LOGIN_URL")),
		ProfilesFile:                     getenv("BROKER_PROFILES_FILE"),
		AirlockListenAddr:                orDefault(getenv("BROKER_AIRLOCK_LISTEN_ADDR"), "127.0.0.1:13381"),
		AirlockTLSListenAddr:             strings.TrimSpace(getenv("BROKER_AIRLOCK_TLS_LISTEN_ADDR")),
		AirlockTLSCertFile:               strings.TrimSpace(getenv("BROKER_AIRLOCK_TLS_CERT_FILE")),
		AirlockTLSKeyFile:                strings.TrimSpace(getenv("BROKER_AIRLOCK_TLS_KEY_FILE")),
		AirlockProxyURL:                  strings.TrimSpace(getenv("BROKER_AIRLOCK_PROXY_URL")),
		AirlockCACertFile:                strings.TrimSpace(getenv("BROKER_AIRLOCK_CA_CERT_FILE")),
		AirlockCAKeyFile:                 strings.TrimSpace(getenv("BROKER_AIRLOCK_CA_KEY_FILE")),
		ProxyCAPool:                      strings.TrimSpace(getenv("BROKER_PROXY_CA_POOL")),
		ProxyReleaseRootsFile:            strings.TrimSpace(getenv("BROKER_PROXY_RELEASE_ROOTS_FILE")),
		ProxyTestCAURL:                   strings.TrimSpace(getenv("BROKER_PROXY_TEST_CA_URL")),
		ProxyTestClockOffsetFile:         strings.TrimSpace(getenv("BROKER_PROXY_TEST_CLOCK_OFFSET_FILE")),
		IntrospectionTestClockOffsetFile: strings.TrimSpace(getenv("BROKER_INTROSPECTION_TEST_CLOCK_OFFSET_FILE")),
		AirlockTestGitHubAPIBase:         strings.TrimSpace(getenv("BROKER_AIRLOCK_TEST_GITHUB_API_BASE")),
		AirlockTestGoogleTokenURL:        strings.TrimSpace(getenv("BROKER_AIRLOCK_TEST_GOOGLE_TOKEN_URL")),
		AirlockTestUpstreamCAFile:        strings.TrimSpace(getenv("BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE")),
		JudgeModelURL:                    strings.TrimSpace(getenv("BROKER_JUDGE_MODEL_URL")),
		JudgeModel:                       strings.TrimSpace(getenv("BROKER_JUDGE_MODEL")),
		JudgeModelProtocol:               orDefault(getenv("BROKER_JUDGE_MODEL_PROTOCOL"), "anthropic-messages"),
		JudgeModelAudience:               strings.TrimSpace(getenv("BROKER_JUDGE_MODEL_AUDIENCE")),
		JudgeModelAccount:                strings.TrimSpace(getenv(judgeModelAccountSetting)),
		ProjectAccessURL:                 policyInputs.ProjectAccessURL,
		ProjectAccessTokenFile:           strings.TrimSpace(getenv("BROKER_PROJECT_ACCESS_TOKEN_FILE")),
		AzureTokenFile:                   orDefault(getenv("BROKER_AZURE_TOKEN_FILE"), secrets.DefaultAzureTokenFile),
		AzureIssuer:                      strings.TrimSpace(getenv("BROKER_AZURE_ISSUER")),
		TailscaleTokenFile:               strings.TrimSpace(getenv("BROKER_TAILSCALE_TOKEN_FILE")),
		EnvoyURL:                         getenv("BROKER_ENVOY_URL"),
		EnvoyWakeTokenFile:               strings.TrimSpace(getenv("BROKER_ENVOY_WAKE_TOKEN_FILE")),
		TrustedProxyHeader:               getenv("BROKER_TRUSTED_PROXY_HEADER"),
	}
	if err := cfg.loadRequesterPlacements(getenv(requesterPlacementsSetting)); err != nil {
		return Config{}, err
	}
	cfg.AirlockTestAnthropicTokenURL = strings.TrimSpace(getenv("BROKER_AIRLOCK_TEST_ANTHROPIC_TOKEN_URL"))
	cfg.AirlockTestIAMCredentialsURL = strings.TrimSpace(getenv("BROKER_AIRLOCK_TEST_IAM_CREDENTIALS_URL"))
	cfg.AirlockTestTailscaleTokenURL = strings.TrimSpace(getenv("BROKER_AIRLOCK_TEST_TAILSCALE_TOKEN_URL"))
	var testSwitchErr error
	if cfg.AirlockTestKubernetesAddress, testSwitchErr = parseAirlockTestKubernetesAddress(getenv("BROKER_AIRLOCK_TEST_KUBERNETES_ADDRESS")); testSwitchErr != nil {
		return Config{}, testSwitchErr
	}
	cfg.AirlockTestKubernetesTokenFile = strings.TrimSpace(getenv("BROKER_AIRLOCK_TEST_KUBERNETES_TOKEN_FILE"))
	cfg.AirlockTestKubernetesCAFile = strings.TrimSpace(getenv("BROKER_AIRLOCK_TEST_KUBERNETES_CA_FILE"))
	if cfg.AirlockTestDialAllow, testSwitchErr = parseAirlockTestDialAllow(getenv("BROKER_AIRLOCK_TEST_DIAL_ALLOW")); testSwitchErr != nil {
		return Config{}, testSwitchErr
	}
	if cfg.AirlockTestResolve, cfg.ProxyTestDialPorts, testSwitchErr = parseAirlockTestResolve(getenv("BROKER_AIRLOCK_TEST_RESOLVE")); testSwitchErr != nil {
		return Config{}, testSwitchErr
	}
	if cfg.AirlockTestKeepValues, testSwitchErr = onOffSetting("BROKER_AIRLOCK_TEST_KEEP_VALUES", getenv("BROKER_AIRLOCK_TEST_KEEP_VALUES")); testSwitchErr != nil {
		return Config{}, testSwitchErr
	}
	if cfg.AirlockTestNoKind, testSwitchErr = onOffSetting("BROKER_AIRLOCK_TEST_NO_KIND", getenv("BROKER_AIRLOCK_TEST_NO_KIND")); testSwitchErr != nil {
		return Config{}, testSwitchErr
	}
	if cfg.AirlockTestAzureAuthority, testSwitchErr = parseAirlockTestHost("BROKER_AIRLOCK_TEST_AZURE_AUTHORITY", getenv("BROKER_AIRLOCK_TEST_AZURE_AUTHORITY")); testSwitchErr != nil {
		return Config{}, testSwitchErr
	}
	if cfg.AirlockTestGitHubAPIHost, testSwitchErr = parseAirlockTestHost("BROKER_AIRLOCK_TEST_GITHUB_API_HOST", getenv("BROKER_AIRLOCK_TEST_GITHUB_API_HOST")); testSwitchErr != nil {
		return Config{}, testSwitchErr
	}
	if cfg.JudgeTestSkipChecks, testSwitchErr = onOffSetting("BROKER_JUDGE_TEST_SKIP_CHECKS", getenv("BROKER_JUDGE_TEST_SKIP_CHECKS")); testSwitchErr != nil {
		return Config{}, testSwitchErr
	}
	if cfg.AzureIssuer != "" {
		if err := oidc.IssuerRefusal("BROKER_AZURE_ISSUER", cfg.AzureIssuer); err != nil {
			return Config{}, err
		}
		if parsed, err := url.Parse(cfg.AzureIssuer); err != nil || parsed.Scheme != "https" || parsed.Host == "" {
			return Config{}, errors.New("BROKER_AZURE_ISSUER must be an absolute https URL")
		}
	}
	for _, req := range []struct{ name, value string }{
		{"BROKER_DATABASE_URL", cfg.DatabaseURL}, {"BROKER_PUBLIC_URL", cfg.PublicURL},
	} {
		if err := requiredSetting(req.name, req.value); err != nil {
			return Config{}, err
		}
	}
	if cfg.DatabaseIAM, err = databaseIAM("BROKER_DATABASE_URL", cfg.DatabaseURL); err != nil {
		return Config{}, err
	}
	publicURL, parseErr := url.Parse(cfg.PublicURL)
	if parseErr != nil || publicURL.Scheme == "" || publicURL.Host == "" || publicURL.Path != "" {
		return Config{}, fmt.Errorf("BROKER_PUBLIC_URL must be an absolute URL with no path: %q", redact.URL(cfg.PublicURL))
	}
	if cfg.MachineLoginURL != "" {
		if err := httpURLSetting("BROKER_MACHINE_LOGIN_URL", cfg.MachineLoginURL); err != nil {
			return Config{}, err
		}
	}
	if cfg.DispatchSignIn && cfg.MachineLoginURL == "" {
		return Config{}, fmt.Errorf("%s=on needs BROKER_MACHINE_LOGIN_URL: a Dispatch sign-in is a device login, which the broker serves only with a machine-login page", dispatchSignInSetting)
	}
	if err := loadEdge(&cfg); err != nil {
		return Config{}, err
	}
	if cfg.SignInWorkspaceDomains, err = parseWorkspaceDomains(getenv(workspaceDomainsSetting)); err != nil {
		return Config{}, err
	}
	if cfg.AirlockClusterRanges, err = ParseAirlockClusterRanges(getenv("BROKER_AIRLOCK_CLUSTER_RANGES")); err != nil {
		return Config{}, err
	}
	if cfg.ProxyPrivateUpstreams, err = ParsePrivateUpstreams(getenv(privateUpstreamSetting)); err != nil {
		return Config{}, err
	}
	for _, upstream := range cfg.ProxyPrivateUpstreams {
		if err = PrivateUpstreamDialable(upstream, cfg.AirlockTestDialAllow, cfg.AirlockClusterRanges); err != nil {
			return Config{}, err
		}
	}
	if len(cfg.ProxyPrivateUpstreams) > 0 && cfg.ProfilesFile == "" {
		return Config{}, fmt.Errorf("%s needs BROKER_PROFILES_FILE: a private destination takes the allowed requests of the dpop blocks that bind its host, and with no profiles file no proxy block binds it", privateUpstreamSetting)
	}
	cfg.kubernetesServiceHost = getenv("KUBERNETES_SERVICE_HOST")
	if err := loadProxyChain(&cfg, getenv("BROKER_PROXY_TEST_RENEWAL_MARGIN")); err != nil {
		return Config{}, err
	}
	if cfg.ProfilesFile != "" && cfg.AirlockProxyURL != "" {
		if err := httpURLSetting("BROKER_AIRLOCK_PROXY_URL", cfg.AirlockProxyURL); err != nil {
			return Config{}, err
		}
	}
	if cfg.JudgeDispatchSettings, err = LoadJudgeDispatch(getenv); err != nil {
		return Config{}, err
	}
	judgeValues := [...]string{cfg.JudgeModelURL, cfg.JudgeModel, cfg.JudgeModelAudience}
	var judgeMissing []string
	for i, setting := range JudgeSettings {
		if judgeValues[i] == "" {
			judgeMissing = append(judgeMissing, setting)
		}
	}
	switch {
	case len(judgeMissing) == len(JudgeSettings) && getenv(judgeModelProtocolSetting) == "" && cfg.JudgeModelAccount == "":
	case len(judgeMissing) == len(JudgeSettings) && cfg.JudgeModelAccount != "":
		return Config{}, fmt.Errorf("%s is set to %q, the service account whose identity token a model judge presents, and no judge is configured: the broker's model judge needs %s; missing %s",
			judgeModelAccountSetting, cfg.JudgeModelAccount, strings.Join(JudgeSettings, ", "), strings.Join(judgeMissing, ", "))
	case len(judgeMissing) > 0:
		return Config{}, fmt.Errorf("the broker's model judge needs %s; missing %s",
			strings.Join(JudgeSettings, ", "), strings.Join(judgeMissing, ", "))
	default:
		if cfg.JudgeDispatchURL == "" {
			return Config{}, fmt.Errorf("the broker's model judge also needs %s and %s", judgeDispatchURLSetting, judgeDispatchExchangeFileSetting)
		}
		if err := httpURLSetting(judgeModelURLSetting, cfg.JudgeModelURL); err != nil {
			return Config{}, err
		}
		if !slices.Contains(judgeModelProtocols, cfg.JudgeModelProtocol) {
			return Config{}, fmt.Errorf("%s must be one of %s, got %q",
				judgeModelProtocolSetting, strings.Join(judgeModelProtocols, ", "), cfg.JudgeModelProtocol)
		}
		if cfg.JudgeModelAccount != "" {
			if !secrets.ValidServiceAccountEmail(cfg.JudgeModelAccount) {
				return Config{}, fmt.Errorf("%s must name one user-managed Google service account, <account id>@<project id>.iam.gserviceaccount.com in lowercase, got %q", judgeModelAccountSetting, cfg.JudgeModelAccount)
			}
			if oidc.IsGoogleServiceAgent(cfg.JudgeModelAccount) {
				return Config{}, fmt.Errorf("%s names a Google-managed service agent, got %q: Google's own services run as it and the broker must not be able to mint its token; name a user-managed account of your own", judgeModelAccountSetting, cfg.JudgeModelAccount)
			}
		}
	}
	if cfg.PolicyConfiguration.SignInOff && len(judgeMissing) == 0 {
		return Config{}, fmt.Errorf("%s=%s refuses at once every request that would wait for a person, so the broker's model judge, which decides such a request, would never run: unset the judge's settings (%s) or %s",
			signInSwitchSetting, signInOffValue, strings.Join(JudgeSettings, ", "), signInSwitchSetting)
	}
	switch {
	case cfg.ProjectAccessURL == "" && cfg.ProjectAccessTokenFile == "":
	case cfg.ProjectAccessTokenFile == "":
		return Config{}, errors.New("BROKER_PROJECT_ACCESS_URL is set and BROKER_PROJECT_ACCESS_TOKEN_FILE is not: the broker presents its own projected ServiceAccount token from that file on every call to Dispatch, so set both or neither")
	case cfg.ProjectAccessURL == "":
		return Config{}, errors.New("BROKER_PROJECT_ACCESS_TOKEN_FILE is set and BROKER_PROJECT_ACCESS_URL is not: that URL names the Dispatch the broker asks about projects, so set both or neither")
	}
	if raw := strings.TrimSpace(getenv(judgeDispatchCheckSetting)); raw != "" {
		issue, ask, ok := strings.Cut(raw, ",")
		if !ok || !ValidJudgeDispatchCheckIDs(issue, ask) {
			return Config{}, errors.New("BROKER_JUDGE_DISPATCH_CHECK must be KEY,UUID for a public issue and an answered ask")
		}
		if cfg.ProjectAccessURL == "" || cfg.ProjectAccessURL != cfg.JudgeDispatchURL {
			return Config{}, errors.New("BROKER_JUDGE_DISPATCH_CHECK requires BROKER_PROJECT_ACCESS_URL and BROKER_JUDGE_DISPATCH_URL to name the same Dispatch URL")
		}
		cfg.JudgeDispatchCheck = &JudgeDispatchCheck{Issue: issue, Ask: ask}
	}
	cfg.ProjectRepositoriesURL = strings.TrimRight(strings.TrimSpace(getenv("BROKER_PROJECT_REPOSITORIES_URL")), "/")
	cfg.ProjectRepositoriesTokenFile = strings.TrimSpace(getenv("BROKER_PROJECT_REPOSITORIES_TOKEN_FILE"))
	switch {
	case cfg.ProjectRepositoriesURL == "" && cfg.ProjectRepositoriesTokenFile == "":
	case cfg.ProjectRepositoriesTokenFile == "":
		return Config{}, errors.New("BROKER_PROJECT_REPOSITORIES_URL is set and BROKER_PROJECT_REPOSITORIES_TOKEN_FILE is not: the broker presents its own projected ServiceAccount token from that file on every read of a project's repositories, so set both or neither")
	case cfg.ProjectRepositoriesURL == "":
		return Config{}, errors.New("BROKER_PROJECT_REPOSITORIES_TOKEN_FILE is set and BROKER_PROJECT_REPOSITORIES_URL is not: that URL names the Dispatch the broker asks which repositories a project's issues resolve to, so set both or neither")
	default:
		if err := httpURLSetting("BROKER_PROJECT_REPOSITORIES_URL", cfg.ProjectRepositoriesURL); err != nil {
			return Config{}, err
		}
	}
	if raw := getenv("BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL"); raw != "" {
		if cfg.kubernetesServiceHost != "" {
			return Config{}, errors.New("BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL is for tests alone and KUBERNETES_SERVICE_HOST is set, so this broker runs in a cluster; take it out")
		}
		if cfg.ProjectAccessURL == "" {
			return Config{}, errors.New("BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL is set and BROKER_PROJECT_ACCESS_URL is not: with no Dispatch URL there is no project-access client; set BROKER_PROJECT_ACCESS_URL and BROKER_PROJECT_ACCESS_TOKEN_FILE, or unset BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL")
		}
		if cfg.ProjectAccessTestFailureTTL, err = parseTestDuration("BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL", raw, 2*time.Second); err != nil {
			return Config{}, err
		}
	}
	if cfg.HoldRequiresDeadline, err = onOffSetting("BROKER_HOLD_REQUIRES_DEADLINE", getenv("BROKER_HOLD_REQUIRES_DEADLINE")); err != nil {
		return Config{}, err
	}
	if cfg.HoldRequiresDeadline && cfg.ProjectAccessURL == "" {
		return Config{}, errors.New("BROKER_HOLD_REQUIRES_DEADLINE is true and BROKER_PROJECT_ACCESS_URL is not set: the deadline rules the hold of refused people, which a broker builds only when it has a Dispatch to ask, so with no URL it holds nobody; set BROKER_PROJECT_ACCESS_URL and BROKER_PROJECT_ACCESS_TOKEN_FILE, or unset BROKER_HOLD_REQUIRES_DEADLINE")
	}
	if cfg.SessionAccountPairs, err = parseSessionAccountPairs("BROKER_SESSION_ACCOUNT_PAIRS", getenv("BROKER_SESSION_ACCOUNT_PAIRS")); err != nil {
		return Config{}, err
	}
	if cfg.SessionHandovers, err = parseSessionHandovers("BROKER_SESSION_HANDOVERS", getenv("BROKER_SESSION_HANDOVERS")); err != nil {
		return Config{}, err
	}
	const moveLegacySetting = "BROKER_LEGACY_SESSION_MOVE_ACCOUNT"
	if account := getenv(moveLegacySetting); account != "" {
		if cfg.SessionMoveLegacyAccount, err = boot.ParsePodAccount(moveLegacySetting, account, account); err != nil {
			return Config{}, err
		}
	}
	if cfg.KMSAppSecrets, err = parseKMSAppSecrets("BROKER_KMS_APP_SECRETS", getenv("BROKER_KMS_APP_SECRETS")); err != nil {
		return Config{}, err
	}
	if cfg.GoogleSessionSecrets, err = parseKMSAppSecrets("BROKER_GOOGLE_SESSION_SECRETS", getenv("BROKER_GOOGLE_SESSION_SECRETS")); err != nil {
		return Config{}, err
	}
	if cfg.TailscaleFederationSecret, err = parseTailscaleFederationSecret("BROKER_TAILSCALE_FEDERATION_SECRET", strings.TrimSpace(getenv("BROKER_TAILSCALE_FEDERATION_SECRET"))); err != nil {
		return Config{}, err
	}
	switch bound := cfg.TailscaleFederationSecret.Secret != ""; {
	case bound && cfg.TailscaleTokenFile == "":
		return Config{}, errors.New("BROKER_TAILSCALE_FEDERATION_SECRET is set and BROKER_TAILSCALE_TOKEN_FILE is not: the broker trades its own projected ServiceAccount token from that file for the bound secret's Tailscale token, so set both or neither")
	case !bound && cfg.TailscaleTokenFile != "":
		return Config{}, errors.New("BROKER_TAILSCALE_TOKEN_FILE is set and BROKER_TAILSCALE_FEDERATION_SECRET is not: that pair names the one secret the broker trades the file's token for, so set both or neither")
	}
	if cfg.SlackChainKMSKey = getenv("BROKER_SLACK_CHAIN_KMS_KEY"); cfg.SlackChainKMSKey != "" && !slackChainKeyName.MatchString(cfg.SlackChainKMSKey) {
		return Config{}, errors.New("BROKER_SLACK_CHAIN_KMS_KEY must be a full Cloud KMS CryptoKey resource name")
	}
	if cfg.AppOperations, err = parseAppOperations("BROKER_GITHUB_APP_OPERATIONS", getenv("BROKER_GITHUB_APP_OPERATIONS")); err != nil {
		return Config{}, err
	}
	if cfg.DirectoryURL = strings.TrimRight(strings.TrimSpace(getenv("BROKER_DIRECTORY_URL")), "/"); cfg.DirectoryURL != "" {
		if !signInIssuerOK(cfg.DirectoryURL) {
			return Config{}, errors.New("BROKER_DIRECTORY_URL must be an absolute https URL, or http to a loopback host")
		}
	}
	if cfg.DirectoryAccount = strings.TrimSpace(getenv("BROKER_DIRECTORY_ACCOUNT")); cfg.DirectoryAccount != "" {
		if !secrets.ValidServiceAccountEmail(cfg.DirectoryAccount) {
			return Config{}, fmt.Errorf("BROKER_DIRECTORY_ACCOUNT must name one user-managed Google service account, <account id>@<project id>.iam.gserviceaccount.com in lowercase, got %q", cfg.DirectoryAccount)
		}
		if oidc.IsGoogleServiceAgent(cfg.DirectoryAccount) {
			return Config{}, fmt.Errorf("BROKER_DIRECTORY_ACCOUNT names a Google-managed service agent, got %q: Google's own services run as it and the broker must not be able to mint its token; name a user-managed reader account of your own", cfg.DirectoryAccount)
		}
		for _, name := range slices.Sorted(maps.Keys(cfg.PolicyConfiguration.ServiceAccounts)) {
			if cfg.PolicyConfiguration.ServiceAccounts[name] == cfg.DirectoryAccount {
				return Config{}, fmt.Errorf("BROKER_DIRECTORY_ACCOUNT names %s, which BROKER_SERVICE_ACCOUNT_SECRETS binds to the secret %s: the directory account is bound to a secret, and a grant of that secret would release the token the group read uses; name a reader account no secret binds", cfg.DirectoryAccount, name)
			}
		}
	}
	if cfg.Identity, err = boot.LoadWithServiceBindings(getenv, policyInputs.ServiceBindings); err != nil {
		return Config{}, err
	}
	if cfg.ServiceLogins, err = serviceLogins(cfg.Identity, policyInputs.loginEntries); err != nil {
		return Config{}, err
	}
	if slices.Contains(cfg.Identity.Services(), podperson.LoginService) {
		return Config{}, fmt.Errorf("BROKER_VM_SERVICES names the service %q, the login service of every person's pod, which no setting may name: a secret could then name it as its owner, so name another service", podperson.LoginService)
	}
	if len(cfg.SessionHandovers) > 0 {
		reserved, err := cfg.Identity.Reservations()
		if err != nil {
			return Config{}, err
		}
		for _, handover := range cfg.SessionHandovers {
			for _, reservation := range reserved {
				if handover.Session == reservation.Session {
					return Config{}, fmt.Errorf("BROKER_SESSION_HANDOVERS names session %q, which the exchange configuration fixes for %q: a fixed name goes to its entry alone", handover.Session, reservation.Principal)
				}
			}
		}
	}
	if len(cfg.ServiceLogins) > 0 {
		if err := cfg.Identity.PodsServed("BROKER_SERVICE_LOGINS"); err != nil {
			return Config{}, err
		}
	}
	front, err := rolefront.Load(getenv, "BROKER_ROLE_FRONT", "BROKER_ROLE_GROUP", "BROKER_ROLE_PRINCIPAL_PREFIX")
	if err != nil {
		return Config{}, err
	}
	var families []identity.RoleFamily
	if front.Enforced() {
		if families, err = identity.ParseRoleFamilies("BROKER_ROLE_FRONT_FAMILIES", getenv("BROKER_ROLE_FRONT_FAMILIES")); err != nil {
			return Config{}, err
		}
	}
	cfg.RoleFront = identity.NewRoleFront(front, families...)
	if err := refuseListsBesideTheRoles(cfg.RoleFront, getenv); err != nil {
		return Config{}, err
	}
	callers, err := parseAPIAccounts("BROKER_API_ACCOUNTS", getenv("BROKER_API_ACCOUNTS"), cfg.Identity)
	if err != nil {
		return Config{}, err
	}
	callerKinds := map[identity.Kind]bool{}
	for _, entry := range callers {
		account, known := api.AccountFor(entry.caller)
		if !known {
			return Config{}, fmt.Errorf("BROKER_API_ACCOUNTS names the caller %q, which this broker does not know, got %q: its callers are %s", entry.caller, entry.text, strings.Join(api.KnownCallers(), ", "))
		}
		if cfg.APIAccounts == nil {
			cfg.APIAccounts = map[identity.Account]api.Account{}
		}
		account.Issuers = entry.issuers
		cfg.APIAccounts[entry.account] = account
		callerKinds[entry.account.Kind] = true
	}
	if err := scopeAppRepositories(cfg.APIAccounts, "BROKER_GITHUB_APP_REPOSITORIES", getenv("BROKER_GITHUB_APP_REPOSITORIES")); err != nil {
		return Config{}, err
	}
	for _, kind := range slices.Sorted(maps.Keys(callerKinds)) {
		if err := cfg.Identity.Serves(kind, identity.UseAPI, identity.Site{Setting: "BROKER_API_ACCOUNTS"}); err != nil {
			return Config{}, err
		}
	}
	if cfg.Introspectors, err = parseIntrospectors("BROKER_EXCHANGE_INTROSPECTORS", getenv("BROKER_EXCHANGE_INTROSPECTORS"), cfg.Identity, cfg.APIAccounts); err != nil {
		return Config{}, err
	}
	if cfg.EnvoyURL != "" {
		if cfg.EnvoyAccountTokenFile = strings.TrimSpace(getenv("BROKER_ENVOY_ACCOUNT_TOKEN_FILE")); cfg.EnvoyAccountTokenFile == "" {
			return Config{}, errors.New("BROKER_ENVOY_URL needs BROKER_ENVOY_ACCOUNT_TOKEN_FILE, the broker's own projected ServiceAccount token, which it presents to the listener")
		}
	}
	if cfg.NATS, err = loadNATSCallout(getenv, cfg.Identity); err != nil {
		return Config{}, err
	}
	if cfg.EnvoyWakeURLs, err = parseHubURLs("BROKER_ENVOY_WAKE_NATS_URLS", getenv("BROKER_ENVOY_WAKE_NATS_URLS"), "BROKER_ENVOY_WAKE_TOKEN_FILE"); err != nil {
		return Config{}, err
	}
	if cfg.EnvoyWakeURLs != nil && cfg.EnvoyWakeTokenFile == "" {
		return Config{}, errors.New("BROKER_ENVOY_WAKE_NATS_URLS needs BROKER_ENVOY_WAKE_TOKEN_FILE, the broker's own projected ServiceAccount token for the hub's audience")
	}
	if cfg.EnvoyWakeURLs == nil && cfg.EnvoyWakeTokenFile != "" {
		if cfg.EnvoyWakeURLs = cfg.NATS.URLs; cfg.EnvoyWakeURLs == nil {
			return Config{}, errors.New("BROKER_ENVOY_WAKE_TOKEN_FILE needs BROKER_ENVOY_WAKE_NATS_URLS, or BROKER_NATS_URLS, the hub whose wake lane the broker publishes on")
		}
	}
	switch lane := strings.TrimSpace(getenv("BROKER_ENVOY_WAKE_LANE")); {
	case lane == "":
	case lane != string(native.LaneMessageIDBrokerWake):
		return Config{}, fmt.Errorf("BROKER_ENVOY_WAKE_LANE must be %s, or unset for wakes through the listener", native.LaneMessageIDBrokerWake)
	case cfg.EnvoyWakeTokenFile == "":
		return Config{}, errors.New("BROKER_ENVOY_WAKE_LANE needs BROKER_ENVOY_WAKE_TOKEN_FILE, the broker's own projected ServiceAccount token for the hub's audience")
	default:
		cfg.EnvoyWakeOnLane = true
	}
	if err := loadNATSHold(getenv, &cfg.NATS); err != nil {
		return Config{}, err
	}
	if err := loadNATSLoginDatabase(getenv, &cfg.NATS); err != nil {
		return Config{}, err
	}
	if cfg.NATSHoldReaders, err = parseNATSHoldReaders(getenv("BROKER_NATS_HOLD_READERS"), cfg.Identity); err != nil {
		return Config{}, err
	}
	for _, reader := range cfg.NATSHoldReaders {
		callerKinds[reader.Kind] = true
	}
	for _, edge := range cfg.NATS.edgeEntries() {
		callerKinds[edge.Account.Kind] = true
		if err := cfg.Identity.Serves(edge.Account.Kind, identity.UseAPI, identity.Site{Setting: NATSServicesVariable, Entry: edge.Text, Edge: true}); err != nil {
			return Config{}, err
		}
	}
	var natsServices []identity.NATSService
	if cfg.NATS.Enabled() {
		for _, entry := range cfg.NATS.Services {
			natsServices = append(natsServices, identity.NATSService{Kind: entry.Account.Kind, Name: entry.Name()})
		}
	}
	shared := identity.Shared{Callers: callerKinds, NATSServices: natsServices, ProfilesFile: cfg.ProfilesFile, RoleFront: cfg.RoleFront}
	if err := cfg.Identity.WithShared(shared).Check(); err != nil {
		return Config{}, err
	}
	if cfg.PodRegistrars, err = parsePodRegistrars(cfg.Identity, "BROKER_POD_REGISTRARS", getenv("BROKER_POD_REGISTRARS")); err != nil {
		return Config{}, err
	}
	if err := cfg.readRestrictedPodServices(getenv("BROKER_RESTRICTED_POD_SERVICES")); err != nil {
		return Config{}, err
	}
	if len(cfg.PodRegistrars) > 0 {
		if err := cfg.Identity.PodsServed("BROKER_POD_REGISTRARS"); err != nil {
			return Config{}, err
		}
	}
	if cfg.PaneRegistrars, err = parsePaneRegistrars("BROKER_PANE_REGISTRARS", getenv("BROKER_PANE_REGISTRARS")); err != nil {
		return Config{}, err
	}
	if cfg.PodOperators, err = parsePodOperators("BROKER_POD_OPERATORS", getenv("BROKER_POD_OPERATORS")); err != nil {
		return Config{}, err
	}
	if err := mappedAccountRefusal(&cfg); err != nil {
		return Config{}, err
	}
	if err := parsePersonPods(&cfg, getenv); err != nil {
		return Config{}, err
	}
	if err := personPodAccountRefusal(&cfg); err != nil {
		return Config{}, err
	}
	if cfg.PersonContainers, cfg.PersonDomain, err = parsePersonContainers(getenv("BROKER_PERSON_CONTAINERS"), getenv("BROKER_PERSON_DOMAIN"), len(cfg.PersonRosters) > 0); err != nil {
		return Config{}, err
	}
	var sessionSeconds int
	ints := []struct {
		name     string
		dst      *int
		def      int
		min, max int
	}{
		{"BROKER_LEASE_SECONDS", &cfg.LeaseSeconds, 900, 1, 3600},
		{"BROKER_SESSION_CARRY_SECONDS", &cfg.SessionCarrySeconds, 43200, 0, 86400},
		{"BROKER_PROOF_SKEW_SECONDS", &cfg.ProofSkewSeconds, 60, 1, 300},
		{"BROKER_ACCESS_TOKEN_SECONDS", &cfg.AccessTokenSeconds, 540, 1, 3600},
		{"BROKER_LAUNCHER_CREDENTIAL_SECONDS", &cfg.LauncherCredentialSeconds, 2592000, 1, 2592000},
		{"BROKER_SWEEP_SECONDS", &cfg.SweepSeconds, 5, 1, 60},
		{"BROKER_DRAIN_SECONDS", &cfg.DrainSeconds, 5, 0, 120},
		{"BROKER_AIRLOCK_IDLE_SECONDS", &cfg.AirlockIdleSeconds, 300, 10, 3600},
		{"BROKER_SIGNIN_SESSION_SECONDS", &sessionSeconds, 86400, 1, 86400},
		{"BROKER_RESULT_GRANT_TEST_SECONDS", &cfg.ResultGrantTestSeconds, 0, 1, 900},
		{"BROKER_NATS_HOLD_POOL_SIZE", &cfg.NATS.HoldPoolSize, 2, 1, 64},
		{"BROKER_NATS_PATH_POOL_SIZE", &cfg.NATS.PathPoolSize, 8, 1, 64},
	}
	for _, i := range ints {
		raw := getenv(i.name)
		if raw == "" {
			*i.dst = i.def
			continue
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < i.min || n > i.max {
			return Config{}, fmt.Errorf("%s must be a whole number between %d and %d, got %q", i.name, i.min, i.max, raw)
		}
		*i.dst = n
	}
	if raw := getenv("BROKER_TEST_SECOND"); raw != "" {
		if cfg.kubernetesServiceHost != "" {
			return Config{}, errors.New("BROKER_TEST_SECOND is for tests alone and KUBERNETES_SERVICE_HOST is set, so this broker runs in a cluster; take it out")
		}
		if cfg.TestSecond, err = parseTestDuration("BROKER_TEST_SECOND", raw, time.Second); err != nil {
			return Config{}, err
		}
	}
	if cfg.TestGiveUp, err = LoadTestGiveUp(getenv); err != nil {
		return Config{}, err
	}
	if !cfg.PolicyConfiguration.SignInOff {
		if cfg.SignIn, err = parseSignIn(getenv, time.Duration(sessionSeconds)*time.Second); err != nil {
			return Config{}, err
		}
	}
	shared.SignInDomain = cfg.SignIn.Domain
	cfg.Identity = cfg.Identity.WithShared(shared)
	if cfg.TestSecond == 0 {
		lease, sweep := time.Duration(cfg.LeaseSeconds)*time.Second, time.Duration(cfg.SweepSeconds)*time.Second
		if model := leasetime.Production(); !model.Survives(lease, sweep) {
			return Config{}, fmt.Errorf("BROKER_LEASE_SECONDS (%d) is too short for BROKER_SWEEP_SECONDS (%d): a session must outlive a gap of %d s that still counts as a broker serving and the time its renewer then takes to renew. The shortest lease that survives both renewers at this sweep is %d s.",
				cfg.LeaseSeconds, cfg.SweepSeconds, leasetime.NotServingSweeps*cfg.SweepSeconds, int(model.Shortest(sweep)/time.Second))
		}
	} else if cfg.LeaseSeconds <= leasetime.NotServingSweeps*cfg.SweepSeconds {
		return Config{}, fmt.Errorf("BROKER_LEASE_SECONDS (%d) must be greater than %d * BROKER_SWEEP_SECONDS (%d) when BROKER_TEST_SECOND is set",
			cfg.LeaseSeconds, leasetime.NotServingSweeps, cfg.SweepSeconds)
	}
	if publicURL.Scheme != "https" && publicURL.Scheme != "http" {
		return Config{}, fmt.Errorf("BROKER_PUBLIC_URL must be an http or https URL, got the scheme %q", publicURL.Scheme)
	}
	return cfg, nil
}

// refuseListsBesideTheRoles refuses, under an enforcing role front, a list that would still admit
// beyond the roles on a path of a family the roles decide. Each is empty in both production
// renders, and the PR that removes the lists (B6) deletes it.
func refuseListsBesideTheRoles(front identity.RoleFront, getenv func(string) string) error {
	for _, list := range []struct {
		setting string
		family  identity.RoleFamily
		why     string
	}{
		{"BROKER_POD_OPERATORS", identity.RoleServices, "a pod account it maps to a person would log in as the service its role names and still act for that person"},
		{"BROKER_PANE_REGISTRARS", identity.RoleExchange, "a registrar's panes would trade for the person and project of its exchange entry, which no role decides"},
		{"BROKER_OIDC_ACCOUNTS", identity.RoleExchange, "an OIDC issuer's workload would trade for the project and person this list gives it, which no role decides"},
		{"BROKER_VM_EXCHANGE_ACCOUNTS", identity.RoleVMs, "a machine's session would name the project and person this list gives its fleet, which no role decides"},
		{"BROKER_VM_EXCHANGE_JOB_ACCOUNTS", identity.RoleVMs, "a machine's session would name the projects this list gives its fleet, which no role decides"},
	} {
		if false && front.Decides(list.family) && strings.TrimSpace(getenv(list.setting)) != "" {
			return &rolefront.SettingError{Setting: list.setting, Err: fmt.Errorf("%s must be unset while BROKER_ROLE_FRONT is enforce and BROKER_ROLE_FRONT_FAMILIES gives the %s family to the roles: %s", list.setting, list.family, list.why)}
		}
	}
	return nil
}

func parseSignInSwitch(value string) (bool, error) {
	switch value {
	case "":
		return false, nil
	case signInOffValue:
		return true, nil
	}
	return false, fmt.Errorf("%s must be %s or unset, got %q", signInSwitchSetting, signInOffValue, value)
}

func checkSignInOff(getenv func(string) string, off bool) error {
	if !off {
		return nil
	}
	var set []string
	for _, setting := range signInOffRefuses {
		if strings.TrimSpace(getenv(setting)) != "" {
			set = append(set, setting)
		}
	}
	if len(set) > 0 {
		verb := "is"
		if len(set) > 1 {
			verb = "are"
		}
		return fmt.Errorf("%s=%s turns the broker's person sign-in off, and %s %s set: set %s=%s or the sign-in settings, not both",
			signInSwitchSetting, signInOffValue, strings.Join(set, ", "), verb, signInSwitchSetting, signInOffValue)
	}
	return nil
}

func parseDispatchSignIn(value string) (bool, error) {
	switch strings.TrimSpace(value) {
	case "":
		return false, nil
	case dispatchSignInOnValue:
		return true, nil
	}
	return false, fmt.Errorf("%s must be %s or unset, got %q", dispatchSignInSetting, dispatchSignInOnValue, value)
}

const gitHubAppFieldSetting = "BROKER_GITHUB_APP_FIELD"

const (
	gitHubAppFieldRequestersSetting = "BROKER_GITHUB_APP_FIELD_REQUESTERS"
	gitHubAppFieldSecretsSetting    = "BROKER_GITHUB_APP_FIELD_SECRETS"
)

func parseGitHubAppFieldRequesters(value string) ([]string, error) {
	var entries []string
	for entry := range strings.FieldsSeq(strings.ReplaceAll(value, ",", " ")) {
		person := strings.Contains(entry, "@")
		if person && !policy.ValidPersonOwner(entry) || !person && !record.ValidService(entry) {
			return nil, fmt.Errorf("%s names %q, which is neither a registered service's name nor a person's lowercase email", gitHubAppFieldRequestersSetting, entry)
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func parseGitHubAppFieldSecrets(value string) ([]string, error) {
	var entries []string
	for entry := range strings.FieldsSeq(strings.ReplaceAll(value, ",", " ")) {
		if _, err := policy.NameToSlug(entry); err != nil {
			return nil, fmt.Errorf("%s names %q, which is no agent-secret name: %v", gitHubAppFieldSecretsSetting, entry, err)
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func parseGitHubAppField(value string) (bool, error) {
	switch value {
	case "":
		return false, nil
	case "off":
		return true, nil
	}
	return false, fmt.Errorf("%s must be off or unset, got %q", gitHubAppFieldSetting, value)
}

const (
	uppercaseNamesSetting  = "BROKER_UPPERCASE_NAMES"
	uppercaseNamesOnValue  = "on"
	uppercaseNamesOffValue = "off"
)

var uppercaseNamesDefault = uppercaseNamesOnValue

func parseUppercaseNames(value string) (bool, error) {
	if value == "" {
		value = uppercaseNamesDefault
	}
	switch value {
	case uppercaseNamesOnValue:
		return false, nil
	case uppercaseNamesOffValue:
		return true, nil
	}
	return false, fmt.Errorf("%s must be %s, %s or unset, got %q", uppercaseNamesSetting, uppercaseNamesOnValue, uppercaseNamesOffValue, value)
}

func parseSignIn(getenv func(string) string, sessionLifetime time.Duration) (approval.SignIn, error) {
	signIn := approval.SignIn{SessionLifetime: sessionLifetime}
	var secretPath string
	into := []*string{&signIn.Issuer, &signIn.ClientID, &secretPath, &signIn.Domain}
	var missing []string
	for i, setting := range SignInSettings {
		*into[i] = strings.TrimSpace(getenv(setting))
		if *into[i] == "" {
			missing = append(missing, setting)
		}
	}
	if len(missing) > 0 {
		return approval.SignIn{}, fmt.Errorf("the broker's approval page needs %s; missing %s", strings.Join(SignInSettings, ", "), strings.Join(missing, ", "))
	}
	if err := oidc.IssuerRefusal(signInIssuerSetting, signIn.Issuer); err != nil {
		return approval.SignIn{}, err
	}
	if !signInIssuerOK(signIn.Issuer) {
		return approval.SignIn{}, fmt.Errorf("%s must be an absolute https URL, or http to a loopback host", signInIssuerSetting)
	}
	var err error
	if signIn.ClientSecret, err = secretFile(signInClientSecretSetting, secretPath); err != nil {
		return approval.SignIn{}, err
	}
	return signIn, nil
}

func signInIssuerOK(issuer string) bool {
	parsed, err := url.Parse(issuer)
	if err != nil || parsed.Host == "" {
		return false
	}
	switch parsed.Scheme {
	case "https":
		return true
	case "http":
		host := parsed.Hostname()
		addr, err := netip.ParseAddr(host)
		return host == "localhost" || err == nil && netaddr.Canonical(addr).IsLoopback()
	}
	return false
}

func secretFile(setting, path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s names a file that cannot be read: %s", setting, fileerr.Class(err))
	}
	value := strings.TrimSpace(string(data))
	if value == "" {
		return "", fmt.Errorf("%s names a file that is empty", setting)
	}
	return value, nil
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}
