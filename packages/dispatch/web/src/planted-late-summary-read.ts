// Planted fault (e2e/planted-faults/b6): 1 s after the page's fetches have all answered, as
// `useDwell`'s timer waits, the page reads the summary of each issue its rows cite, which the
// batched read of reference targets already answered, a prefetch on a page timer. The row of
// `issue-page-g.e2e.ts` that reads every row at both widths claims no row reads a target of its
// own; only a wait that runs the page's timers sees these reads.
const realFetch = window.fetch.bind(window);
const cited = new Set<string>();
let inFlight = 0;
let idle: number | undefined;
let read = false;
const arm = () => {
  window.clearTimeout(idle);
  if (read || inFlight > 0) return;
  idle = window.setTimeout(() => {
    if (read || inFlight > 0 || cited.size === 0) return;
    read = true;
    for (const key of cited) {
      void realFetch(`/api/v1/issues/${encodeURIComponent(key)}/summary`).catch(() => undefined);
    }
  }, 1_000);
};
const interceptFetch = (...args: Parameters<typeof fetch>) => {
  const [input] = args;
  const url = new URL(input instanceof Request ? input.url : String(input), window.location.href);
  if (url.pathname === "/api/v1/reference-targets") {
    for (const ref of url.searchParams.getAll("ref")) {
      const key = /^dispatch:\/\/([^/#@]+)$/.exec(ref)?.[1];
      if (key !== undefined) cited.add(key);
    }
  }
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
