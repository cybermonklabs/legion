# One exclusive operation that waited 600 s for the barrier and then finished.
include "day"; day | .[500].jsonPayload.exclusiveWaitMaxSeconds = 600
