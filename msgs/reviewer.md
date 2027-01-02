The next head of the `gap` is `@@HEAD@@` on `feat/infra-9590-follow-gap`. What changed since `3d42b329e09d` is one commit: `git diff 3d42b329e09d @@HEAD12@@`.

- **The defect, a topic that Envoy puts off:** `lacks` in `follow/topics.go` now skips only the topics whose own change is open. The end of another copy's topic goes out beside a follow that waits. Two tests hold it: `TestHost_ATopicThatEnvoyPutsOffStopsNothing`, and a live one with the real read service, `TestFollow_ATopicThatEnvoyPutsOffStopsNothing`.
- **The small window in `gapIsQueued`:** `hasAGap` is gone. The list alone holds the state, as a count of the gaps on their way, so a second gap that comes in between is not forgotten.
- **Your two sentences:** both are corrected, in `ARCHITECTURE.md` and at `ListAt`.
- **The read service's release:** the guide and the changelog entry name 104.0.0 as the first one that says whether a newer copy runs.
- **Two tests more,** for rules that planted faults showed without one: a wait under 15 seconds is not named, and the command brings no gap beside Envoy's own after a whole list.

Two of your smaller points I leave as they are:

- **Three copies with a kill at the wrong moment:** the architect lets this stay open.
- **One shared function for the count of dots:** `fanouttest/lists.go` is a test's own model, with a rule for GitHub beside it, and a shared function would widen the public `contracts` package for one line.
