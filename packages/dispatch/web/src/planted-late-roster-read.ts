// Planted fault (e2e/planted-faults/b6): 1 s after the Verification view is drawn and the page's
// fetches have all answered, as `useDwell`'s timer waits, the page reads the full roster, a
// prefetch on a page timer. The row of `issue-page-v.e2e.ts` that works the view by the keyboard
// claims `t k` sends no full-roster read; only a wait that runs the page's timers sees this read.
const realFetch = window.fetch.bind(window);
let inFlight = 0;
let idle: number | undefined;
let read = false;
const drawn = () => document.querySelector("[data-verification-body]") !== null;
const arm = () => {
  window.clearTimeout(idle);
  idle = undefined;
  if (read || inFlight > 0 || !drawn()) return;
  idle = window.setTimeout(() => {
    idle = undefined;
    if (read || inFlight > 0 || !drawn()) return;
    read = true;
    void realFetch("/api/v1/agents").catch(() => undefined);
  }, 1_000);
};
const interceptFetch = (...args: Parameters<typeof fetch>) => {
  inFlight += 1;
  window.clearTimeout(idle);
  idle = undefined;
  const answer = realFetch(...args);
  void answer
    .catch(() => undefined)
    .finally(() => {
      inFlight -= 1;
      arm();
    });
  return answer;
};
window.fetch = new Proxy(window.fetch, {
  apply: (_target, _receiver, args: Parameters<typeof fetch>) => interceptFetch(...args),
});
// `t k` draws the view from reads the page already holds, so the view's drawing arms the timer
// as well as a fetch's answer.
new MutationObserver(() => {
  if (idle === undefined) arm();
}).observe(document, { childList: true, subtree: true });
