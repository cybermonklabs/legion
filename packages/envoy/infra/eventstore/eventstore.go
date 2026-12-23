// Package eventstore renders Legion's event store with no cloud's types: the files of its
// ClickHouse server (config.d, users.d and the access-sync script), its logins and their password
// digests, and the bus reader's configuration, command and environment. A cloud's component turns
// them into that cloud's resources, as gcp:EventStore turns them into a StatefulSet, a Deployment
// and the objects beside them, so every cloud runs the same files. They meet the contract of
// "What a deployment must provide" in packages/envoy/internal/dispatch/telemetry/REFERENCE.md.
package eventstore

import (
	"crypto/sha256"
	"encoding/hex"
)

// The server's ports: HTTP and native, which clients reach; the interserver port, which the
// Replicated database engine refuses to run without; and ClickHouse Keeper's client and Raft
// ports, Keeper running inside the server as a one-node ensemble on loopback.
const (
	HTTPPort            = 8123
	NativePort          = 9000
	InterserverHTTPPort = 9009
	KeeperPort          = 9181
	KeeperRaftPort      = 9234
)

// ReaderHTTPPort is where the reader answers /ping, /ready and /metrics, the port of
// LEGION_READER_HTTP_ADDRESS's default, which ReaderEnv leaves unset.
const ReaderHTTPPort = 4195

// Where the server keeps its data and reads its configuration, and the file the component writes
// in each configuration directory. The server image's own config.xml and users.xml stay as the
// image ships them; ConfigFile and UsersFile override them. A cloud mounts ConfigDir and UsersDir
// whole, so a file the image put there does not apply, and mounts UsersDir as a directory that
// updates in place, since the server reloads users.d when a file in it changes.
const (
	DataDir    = "/var/lib/clickhouse"
	ConfigDir  = "/etc/clickhouse-server/config.d"
	UsersDir   = "/etc/clickhouse-server/users.d"
	ConfigFile = "legion.xml"
	UsersFile  = "users.xml"
)

// ScriptsDir holds AccessSyncFile, the script the access-sync sidecar runs (AccessSync).
const (
	ScriptsDir     = "/etc/legion/event-store"
	AccessSyncFile = "access-sync.sh"
)

// ReaderConfigDir holds ReaderConfigFile, the reader's configuration (ReaderConfig).
const (
	ReaderConfigDir  = "/etc/legion/reader"
	ReaderConfigFile = "redpanda-connect.yaml"
)

// The uids the two images run as: clickhouse/clickhouse-server's user clickhouse, and
// redpandadata/connect's user connect.
const (
	ServerUID = 101
	ReaderUID = 10001
)

// The server container's environment. ReplicaEnv holds the server's {replica} macro (ConfigXML),
// which a cloud sets to a name unique to the server, its pod's name on Kubernetes.
// SkipUserSetupEnv, set to "1", keeps the image's entrypoint from writing
// users.d/default-user.xml, which a read-only users.d refuses, failing the start.
const (
	ReplicaEnv       = "CLICKHOUSE_REPLICA"
	SkipUserSetupEnv = "CLICKHOUSE_SKIP_USER_SETUP"
)

// Database is the database Legion's migrations write, which AccessSync makes.
const Database = "events"

// The logins users.d holds (UsersXML): the schema runner's, which Dispatch applies the migrations
// as; the reader's; and the two read logins, of the roles legion_reader and
// legion_dispatch_reader.
const (
	SchemaUser         = "legion_schema"
	BusWriterUser      = "legion_connect"
	ReaderUser         = "legion_read"
	DispatchReaderUser = "legion_dispatch"
)

// Passwords are the four logins' passwords, each of letters and digits alone: BusWriter goes into
// the reader's DSN as it is (LEGION_READER_CLICKHOUSE_PASSWORD).
type Passwords struct {
	Schema, BusWriter, Reader, DispatchReader string
}

// PasswordDigest is password's SHA-256 as lowercase hex, users.d's password_sha256_hex, so the
// file holds no password.
func PasswordDigest(password string) string {
	sum := sha256.Sum256([]byte(password))
	return hex.EncodeToString(sum[:])
}
