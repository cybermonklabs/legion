# One line whose GitHub group has no applied.
include "day"; day | del(.[500].jsonPayload.consumers["legion-go-ACME-github"].applied)
