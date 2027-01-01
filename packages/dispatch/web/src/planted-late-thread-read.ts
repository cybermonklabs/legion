// Planted fault (e2e/planted-faults/b6): 1 s after the page's fetches have all answered, as
// `useDwell`'s timer waits, the Threads tab reads the comment of its first reply row, a prefetch
// on a page timer. The row of `issue-threads-tab.e2e.ts` whose first load of the Threads tab
// starts nothing later claims the load reads no row's thread; only a wait that runs the page's
// timers sees this read.
const realFetch = window.fetch.bind(window);
let inFlight = 0;
let idle: number | undefined;
let read = false;
const arm = () => {
  window.clearTimeout(idle);
  if (read || inFlight > 0) return;
  idle = window.setTimeout(() => {
    const row = document
      .querySelector("[data-issue-threads-list] [data-inbox-row^='reply:']")
      ?.getAttribute("data-inbox-row")
      ?.slice("reply:".length);
    if (read || inFlight > 0 || row == null) return;
    read = true;
    void realFetch(`/api/v1/comments/${encodeURIComponent(row)}`).catch(() => undefined);
  }, 1_000);
};
const interceptFetch = (...args: Parameters<typeof fetch>) => {
  inFlight += 1;
  window.clearTimeout(idle);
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
