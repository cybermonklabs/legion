package docstest

const (
	HistoryA1                  = "80720000-0000-4000-8000-000000000001"
	HistoryA1RefKey            = "HIST-1/spec"
	HistoryA1Markdown          = ":::requirement{#r-one}\nCafé 🧪 echo echo.\n:::\n\n:::requirement\nSame words.\n:::\n\n:::requirement\nSame words.\n:::\n"
	HistoryA2                  = "80720000-0000-4000-8000-000000000002"
	HistoryA10                 = "80720000-0000-4000-8000-000000000010"
	HistoryCollisions          = ":::requirement{#history-v1-p2}\nReserved.\n:::\n\n:::requirement{#history-v1-p2-c1}\nReserved twice.\n:::\n\n:::requirement\nUnnamed.\n:::\n"
	HistoryCollisionsDocument  = "80720000-0000-4000-8000-000000000031"
	HistoryCollisionsRefKey    = "HIST-11/spec"
	HistoryRepeatedIDs         = ":::requirement{#history-v1-p2}\nOne.\n:::\n\n:::requirement{#history-v1-p2}\nTwo.\n:::\n\n:::requirement\nThree.\n:::\n"
	HistoryRepeatedIDsDocument = "80720000-0000-4000-8000-000000000032"
	HistoryRepeatedIDsRefKey   = "HIST-12/spec"
)
