# The same window from 00:30, with the GitHub consumer's lastHandledAt flat from 08:00 to 09:00:
# a whole clock hour, but across the window's hours 7 and 8, so the hour rule passes it.
include "samples"; [range(0; 1470) | sample(.)] | map(.startedAt = "2026-01-01T00:30:00Z") | to_entries |
  map(.key as $n | .value | if $n >= 480 and $n < 540 then .consumers[1].lastHandledAt = handled(479) else . end)
