# A window from 00:00:30, the pod's start inside its first minute. In hour 0 of the window the GitHub
# consumer applies only in the boot minute, the line of 00:00, which starts before S and counts in
# hour 0; the lines of 00:01 to 01:00, which start inside hour 0, apply nothing.
include "day"; day | to_entries | map(.key as $n | .value | if $n >= 1 and $n <= 60 then .jsonPayload.consumers["legion-go-ACME-github"].applied = 0 else . end)
