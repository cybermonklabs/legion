/** Diagnostic only, never merged: a log of each Inbox open watch's arms, stops and ends, which the
 *  press harness reads into each press record. */
export function diagTrace(event: string, extra: Record<string, unknown> = {}): void {
  const w = window as unknown as { __inboxOpenTrace?: object[] };
  if (w.__inboxOpenTrace === undefined) w.__inboxOpenTrace = [];
  w.__inboxOpenTrace.push({ e: event, t: Math.round(performance.now() * 10) / 10, ...extra });
}

type Seen = { readonly id: string; readonly render: number; readonly at: number | "taken" };

/** A second observer of element entries, so an end can say which entries Chromium had queued and
 *  not yet delivered (`takeRecords`) and when the rest reached an observer. */
export function diagObserver(prefix: string, from: number) {
  const seen: Seen[] = [];
  const keep = (entries: PerformanceEntryList, at: number | "taken") => {
    for (const entry of entries as (PerformanceEntry & { identifier: string; renderTime: number })[]) {
      if (!entry.identifier.startsWith(prefix) || entry.renderTime <= from) continue;
      seen.push({
        at: at === "taken" ? at : Math.round((at - from) * 10) / 10,
        id: entry.identifier.slice(prefix.length),
        render: Math.round((entry.renderTime - from) * 10) / 10,
      });
    }
  };
  const observer = new PerformanceObserver((list) => keep(list.getEntries(), performance.now()));
  observer.observe({ type: "element" });
  return {
    pending: () => {
      const before = seen.length;
      keep(observer.takeRecords(), "taken");
      return { delivered: seen.slice(0, before), taken: seen.slice(before) };
    },
    later: (event: string) => {
      setTimeout(() => {
        keep(observer.takeRecords(), "taken");
        observer.disconnect();
        diagTrace(event, { seen });
      }, 250);
    },
  };
}
