# Transparent acceptance-response observer

The first own-picture `acceptReads` observer attached a `data` listener before the gate's delayed `response.pipe(answer)`.
That starts the upstream stream, so `answers-accepts-late` can lose its body before forwarding.
`ReadLateCardCut` identified this by source; no revised real-host run used that observer.
The observer therefore cannot qualify delayed-answer schedules in its first form.

The repair must collect each observed acceptance/state response's exact bytes once, record its real status and decoded body, then forward those same bytes only when the existing gate releases the answer.
This lets the E accepted-before-note cut observe a real accepted response while the base has not received it.
Other routes keep their existing forwarding.
The source repair alone is no runtime proof: a throwaway two-endpoint smoke must verify byte-identical normal and delayed responses, with no downstream response before release and preserved non-2xx status.
