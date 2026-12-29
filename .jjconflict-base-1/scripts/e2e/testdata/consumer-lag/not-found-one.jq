# One sample in which the GitHub consumer reads unavailable because NATS does not find it.
include "samples"; day | .[700].consumers[1].unavailable = not_found(10014; "consumer")
