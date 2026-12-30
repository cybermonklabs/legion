# The wake consumer appears in no line all day.
include "day"; day | map(del(.jsonPayload.consumers["legion-go-ACME-wake"]))
