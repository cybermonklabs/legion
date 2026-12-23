// Preload only in hooks whose test is about the reader's result or survival, not the wait limit.
// Keep both deadline checks still: the starter's timer and the poll loop's monotonic clock.
// Polls, the wall clock used to tell stale results from fresh ones, and the reader process are real.
import { OPEN_ASKS_TIMEOUT_MS } from "../hooks/open-asks-bounds"

performance.now = () => 0
const sleep = Bun.sleep
const deadline = new Promise<never>(() => {})
Bun.sleep = (delay: number | Date) => (delay === OPEN_ASKS_TIMEOUT_MS ? deadline : sleep(delay))
