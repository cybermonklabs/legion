# A healthy day whose sample of minute 700, line 701, is half-written, as a sampler killed while
# writing it leaves it: a fault of the instrument, so the verdict is UNKNOWN naming that line.
include "samples"; day | .[700] |= (tojson | .[0:80])
