package eventstore

import (
	"crypto/sha256"
	"encoding/hex"
)

const (
	HTTPPort            = 8123
	NativePort          = 9000
	InterserverHTTPPort = 9009
	KeeperPort          = 9181
	KeeperRaftPort      = 9234
)

const ReaderHTTPPort = 4195

const (
	DataDir    = "/var/lib/clickhouse"
	ConfigDir  = "/etc/clickhouse-server/config.d"
	UsersDir   = "/etc/clickhouse-server/users.d"
	ConfigFile = "legion.xml"
	UsersFile  = "users.xml"
)

const (
	ScriptsDir     = "/etc/legion/event-store"
	AccessSyncFile = "access-sync.sh"
)

const (
	ReaderConfigDir  = "/etc/legion/reader"
	ReaderConfigFile = "redpanda-connect.yaml"
)

const (
	ServerUID = 101
	ReaderUID = 10001
)

const (
	ReplicaEnv       = "CLICKHOUSE_REPLICA"
	SkipUserSetupEnv = "CLICKHOUSE_SKIP_USER_SETUP"
)

const Database = "events"

const (
	SchemaUser         = "legion_schema"
	BusWriterUser      = "legion_connect"
	ReaderUser         = "legion_read"
	DispatchReaderUser = "legion_dispatch"
)

type Passwords struct {
	Schema, BusWriter, Reader, DispatchReader string
}

func PasswordDigest(password string) string {
	sum := sha256.Sum256([]byte(password))
	return hex.EncodeToString(sum[:])
}
