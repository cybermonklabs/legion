# One sample lacks the GitHub consumer.
include "samples"; day | .[500].consumers |= map(select(.name != "legion-go-ACME-github"))
