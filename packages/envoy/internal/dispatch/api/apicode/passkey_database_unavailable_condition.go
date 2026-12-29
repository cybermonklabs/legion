package apicode

// PasskeyDatabaseUnavailable is an administrator's passkey request while the passkey store has no
// database connection pool, answered DATABASE_UNAVAILABLE.
var PasskeyDatabaseUnavailable = Condition{"the passkey store has no database connection pool"}
