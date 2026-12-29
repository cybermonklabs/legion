# The GitHub consumer's lastHandledAt stays at one value for the whole hour 7 of the window,
# [S + 7 h, S + 8 h), with nothing waiting and every age null, as a GitHub consumer left on the
# filter that hears no repository reads, while the other two consumers' values advance.
include "samples"; day | to_entries | map(.key as $n | .value | if $n >= 420 and $n < 480 then .consumers[1].lastHandledAt = handled(419) else . end)
