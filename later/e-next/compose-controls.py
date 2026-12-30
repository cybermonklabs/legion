# retry_stop_controls(product): three commits, each of which breaks one rule of part E that a Retry-then-Stop row checks.
def retry_stop_controls(product):
    out = {}
    p = "packages/envoy-client/src/host/identity.ts"
    t = one(show(product, p), '''  if (key !== undefined && (person !== undefined || source === "dispatch"))
    names.push({ ...name("later-attempt", origin, "key", key), editedAt });
  else if (person !== undefined)
    names.push({ ...name("later-attempt", origin, person.id), editedAt });
''', '''  if (person !== undefined) names.push({ ...name("later-attempt", origin, person.id), editedAt });
  else if (key !== undefined && source === "dispatch")
    names.push({ ...name("later-attempt", origin, "key", key), editedAt });
''')
    out["own-key-hidden"] = compose(product, {p: t}, "control: a Retry with a key of its own counts as the same message")

    p = "packages/claude-envoy/src/claude-record-delivery.ts"
    t = one(show(product, p), '''    async savedWithdrawals(withdrawn) {
      const runtime = input.runtime()
''', '''    async savedWithdrawals(withdrawn) {
      if (withdrawn.length >= 0) return withdrawn
      const runtime = input.runtime()
''')
    out["withdrawals-unfiltered"] = compose(product, {p: t}, "control: a Stop reports each message as taken back, also one whose card stands")

    p = "packages/daemon/internal/claudebridge/stop.go"
    t = one(show(product, p), '''	n := len(slices.DeleteFunc(captured, withdraw))
	b.queue = slices.Delete(b.queue, n, len(captured))
''', '''	for _, d := range captured {
		withdraw(d)
	}
''')
    out["queue-kept"] = compose(product, {p: t}, "control: the bridge names a queued message as taken back and leaves it in the queue")
    return {k: v.strip() for k, v in out.items()}
