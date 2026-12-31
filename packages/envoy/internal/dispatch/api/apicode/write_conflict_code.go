package apicode

import "net/http"

// WriteConflict refuses a write that lost to another one: Postgres ended each of its attempts (a
// serialization failure or a deadlock), what it locks changed in each of its rounds, or an issue that
// it had looked for in vain appeared. It stored nothing, but a change that goes issue by issue keeps
// what it wrote before. Off the API it also ends the completion of a GitHub link, whose link has ended
// then, so the person starts again.
var WriteConflict = both("WRITE_CONFLICT", http.StatusServiceUnavailable,
	"Other writes met this one at each of its attempts, or at an earlier one after which no further attempt could start: the database ended it for another write, what it reads changed while it took its locks, or an issue that it had looked for and not found was created. Nothing of it is stored, except where a change goes issue by issue: that keeps what it wrote before, and its answer names those of the issues that you can see. Send the same request again: the undo of a command goes on after the rows it already reversed.")
