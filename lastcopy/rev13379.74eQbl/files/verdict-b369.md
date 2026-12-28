Verdict: APPROVE at b3695d6830b418c84ef4064d5e50520feaa97aa1

This head is a fast-forward of f5b318f7, which I approved above. `git diff f5b318f7 b3695d68` changes one line, in `docs/testing/running-tests-with-bazel.md`. That line is now "A Go case's measured time includes both its subtests' work and their wait for a parallel slot.", word for word from main fd9344b1. This fixes the smaller finding of my f5b318f7 verdict. No other file changed, so the converter patch, checker, fixtures, Dispatch code and rows are as at f5b318f7.

Ratchet: unchanged from f5b318f7. The case ratchet still refuses a new slow test outside the Dispatch command's tests, because no other test can import `slotwait`. Inside them, it does not count time spent queued for a Dispatch process slot, and the first verdict comment names three limits.
