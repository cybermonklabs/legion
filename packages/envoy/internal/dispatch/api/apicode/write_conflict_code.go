package apicode

import "net/http"

// WriteConflict is a write that another one met in Postgres (a serialization failure or a deadlock),
// after three attempts, or after fewer where no further one could start. The same request can be sent
// again: the write stored nothing, or it is a command's reversal, which goes on after the rows that it
// reversed. Completing a GitHub link is the exception: its link has ended, so the person starts again.
var WriteConflict = both("WRITE_CONFLICT", http.StatusServiceUnavailable)
