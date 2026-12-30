# A window from 00:30, so its hours run from half past: lines from 00:30 to 00:29 the next day. The
# GitHub consumer applies nothing from 07:30 to 08:30, the whole hour 7 of the window.
include "day"; [range(30; 1470) | line(.)] | to_entries |
  map(.key as $n | .value | if $n >= 420 and $n < 480 then .jsonPayload.consumers["legion-go-ACME-github"].applied = 0 else . end)
