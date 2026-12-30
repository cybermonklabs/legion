package apicode

import "net/http"

// WriteConflict is a write that Postgres ended for another one (a serialization failure or a
// deadlock). Off the API it also ends the completion of a GitHub link, whose link has ended then, so
// the person starts again.
var WriteConflict = both("WRITE_CONFLICT", http.StatusServiceUnavailable, "Another write met this one in the database at each of its three attempts, or at an earlier one after which no further attempt could start. Send the same request again: this write stored nothing, and the undo of a command goes on after the rows it already reversed.")
