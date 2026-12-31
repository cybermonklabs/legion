// Planted fault (e2e/planted-faults/b6), the probe TNDeep10451 planted in its review of #10451:
// once the page's fetches have all answered and none has started for 300 ms, the page fetches the
// Dashboard's chunk, a prefetch on a page timer. The row of `issue-dashboard-today.e2e.ts` that
// loads today's page claims it fetches that chunk only when the Dashboard tab opens.
const realFetch = window.fetch.bind(window);
let inFlight = 0;
let idle: number | undefined;
let prefetched = false;
const arm = () => {
  window.clearTimeout(idle);
  if (prefetched || inFlight > 0) return;
  idle = window.setTimeout(() => {
    if (prefetched || inFlight > 0) return;
    prefetched = true;
    void import("./features/dashboard/DashboardTab");
  }, 300);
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
