// A storage read with a deadline that ends the read itself: read(signal) gets an AbortSignal, and when ms pass first
// the signal is aborted, which ends the read's storage request (lib/gcs.mjs), and the caller gets an error of code
// ETIMEDOUT whose text names no path and no server text.

export const DEADLINE_CODE = "ETIMEDOUT";

// read(signal)'s answer, or a rejection of code ETIMEDOUT once ms have passed, with the signal aborted. The timer is
// cleared when the read settles. It stays referenced: a read that holds no handle of its own (a fake) still ends at
// the deadline, not in an empty event loop.
export function withDeadline(read, ms) {
  const controller = new AbortController();
  let timer;
  const expired = new Promise((_, reject) => {
    timer = setTimeout(() => {
      const error = Object.assign(new Error("a storage read passed its deadline"), {
        code: DEADLINE_CODE,
      });
      reject(error);
      controller.abort(error);
    }, ms);
  });
  return Promise.race([Promise.resolve().then(() => read(controller.signal)), expired]).finally(
    () => clearTimeout(timer)
  );
}
