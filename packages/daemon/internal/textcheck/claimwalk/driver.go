package claimwalk

import (
	"go/types"
	"strings"
)

// DriverPackage identifies the database driver packages whose calls can send
// statements. Both the claims walk and ompsessions' transaction guard use it.
func DriverPackage(path string) bool {
	return path == "github.com/jackc/pgx/v5" || strings.HasPrefix(path, "github.com/jackc/pgx/v5/") ||
		path == "database/sql" || path == "database/sql/driver"
}

// AllowedDriverMethods names methods that run no statement resolving a server
// name: handle teardown, transaction completion, handle inspection and reading
// an existing result. Each key uses the type that declares the method; a large
// object's Close, for example, is not a connection's Close.
var AllowedDriverMethods = []string{
	"github.com/jackc/pgx/v5.Conn.Close",
	"github.com/jackc/pgx/v5.Conn.IsClosed",
	"github.com/jackc/pgx/v5.Conn.PgConn",
	"github.com/jackc/pgx/v5.Tx.Commit",
	"github.com/jackc/pgx/v5.Tx.Rollback",
	"github.com/jackc/pgx/v5.Row.Scan",
	"github.com/jackc/pgx/v5.Rows.Next",
	"github.com/jackc/pgx/v5.Rows.Scan",
	"github.com/jackc/pgx/v5.Rows.Close",
	"github.com/jackc/pgx/v5.Rows.Err",
	"github.com/jackc/pgx/v5/pgconn.CommandTag.RowsAffected",
	"github.com/jackc/pgx/v5/pgconn.MultiResultReader.Close",
	"github.com/jackc/pgx/v5/pgconn.ResultReader.Close",
	"github.com/jackc/pgx/v5/pgxpool.Conn.Release",
	"database/sql.Tx.Commit",
	"database/sql.Tx.Rollback",
	"database/sql.Row.Scan",
	"database/sql.Rows.Close",
}

// DriverConstructors names functions that parse connection settings or open a
// connection with its startup packet alone. They send no SQL. The ompsessions
// guard permits these only in its connection constructor, because their raw
// handles must not leave that package's transaction boundary.
var DriverConstructors = []string{
	"github.com/jackc/pgx/v5.Connect",
	"github.com/jackc/pgx/v5.ConnectConfig",
	"github.com/jackc/pgx/v5.ParseConfig",
	"database/sql.Open",
}

// These calls take strings but send no statement. They are not permissions for
// ompsessions to expose or create raw driver handles outside its helper.
// The implementations below are checked against pgx v5.13.0. A pgx update must
// check that each body still has the stated effect and sends no SQL text.
var nonStatementDriverCalls = map[string]string{
	"github.com/jackc/pgx/v5/pgxpool.ParseConfig":                    "parses a connection URL without opening a connection",
	"github.com/jackc/pgx/v5/pgconn.PgConn.ParameterStatus":          "reads a parameter cached from the server's startup messages",
	"github.com/jackc/pgx/v5/pgtype.Map.TypeForName":                 "looks up a registered codec in a local map",
	"github.com/jackc/pgx/v5/pgconn.Pipeline.SendDeallocate":         "sends protocol Close for a prepared-statement name, not SQL text",
	"github.com/jackc/pgx/v5/internal/stmtcache.Cache.Invalidate":    "updates only the client-side statement-description cache",
	"github.com/jackc/pgx/v5/internal/stmtcache.LRUCache.Invalidate": "deletes and unlinks a client-side cached statement description",
	"github.com/jackc/pgx/v5/internal/sanitize.Query.init":           "lexes SQL into query parts without sending SQL or protocol messages",
}

// DeclaringType gives the declaring type's path-qualified key and display name.
// An unnamed interface receiver uses selection's receiver when one is available.
// A package function or an unnamed receiver gives two empty strings.
func DeclaringType(method *types.Func, selection *types.Selection) (key, name string) {
	signature := method.Type().(*types.Signature)
	if signature.Recv() == nil {
		return "", ""
	}
	receiver := signature.Recv().Type()
	if _, ok := types.Unalias(receiver).(*types.Interface); ok && selection != nil {
		receiver = selection.Recv()
	}
	pointer := ""
	if p, ok := types.Unalias(receiver).(*types.Pointer); ok {
		receiver, pointer = p.Elem(), "*"
	}
	named, ok := types.Unalias(receiver).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return "", ""
	}
	object := named.Obj()
	return object.Pkg().Path() + "." + object.Name(), pointer + object.Pkg().Name() + "." + object.Name()
}
