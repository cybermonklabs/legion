// Package deliveryacceptance holds Legion's opt-in delivered tests: each drives a real run of a
// delivered behaviour through the repository's e2e drivers, with real Dispatch, GitHub, model and
// message transports, and reads its verdict from what the run recorded. Every test skips before
// any external work unless LEGION_DELIVERY_ACCEPTANCE=1, and with it set fails, never skips, when
// its real configuration is missing. The package's other tests hold the harness itself to its
// rules and need nothing outside the repository.
package deliveryacceptance
