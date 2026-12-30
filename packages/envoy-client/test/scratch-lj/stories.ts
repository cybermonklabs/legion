const [dir, head, seedText, stepsText, secondsText] = Bun.argv.slice(2) as string[];
const { ListOrder } = await import(`${dir}/list-orders`);
const { ListLibrary } = await import(`${dir}/list-order-library`);
const { ListHost } = await import(`${dir}/list-order-host`);
const { drawOrder, playOrder } = await import(`${dir}/list-order-search`);
let log: any[] = []; let cut: number | undefined;
const reset = () => { log = []; cut = undefined; };
const L = ListLibrary.prototype as any, H = ListHost.prototype as any, O = ListOrder.prototype as any;
const news = (one: any) => [...one.saves];
const after = (name: string, entry: (args: any[], result: any) => object) => {
  const old = L[name];
  L[name] = function (...args: any[]) {
    const before = new Set(news(this).map(({ id }: any) => id)); const wasAsked = this.isHostAsked;
    const result = old.apply(this, args);
    log.push({ ...entry(args, result), queued: news(this).filter(({ id }: any) => !before.has(id)).map(({ news }: any) => news), waiting: news(this).map(({ news }: any) => news), wasAsked, isAsked: this.isHostAsked });
    return result;
  };
};
after("sends", (_a, call) => ({ t: "send", call }));
after("answer", ([call, said]) => ({ t: "answer", call, said, status: typeof said === "string" ? said : said.status, list: said.list }));
after("whole", ([words]) => ({ t: "whole", words }));
after("saved", ([id]) => ({ t: "saved", id }));
after("signIn", ([why]) => ({ t: "signIn", why }));
after("pastGaps", () => ({ t: "pastGaps" }));
after("heartbeat", ([, mail]) => ({ t: "heartbeat", mail }));
const starts = H.starts; H.starts = function (disk: any) { log.push({ t: "start", disk, follows: [...this.follows], queued: [], waiting: [] }); return starts.call(this, disk); };
const savesOf = H.saves; H.saves = function () { const entry = savesOf.call(this); if (entry !== undefined) log.push({ t: "written", news: entry.news, queued: [], waiting: [] }); return entry; };
const play = O.play; O.play = function (act: any) { const done = play.call(this, act); if (cut === undefined && this.faults.length > 0) cut = log.length; return done; };
const ELSE = "changed_elsewhere", X = ["t", "u"];
const on = (one: any) => one.takenOn.filter((o: any) => o.reason === ELSE).map((o: any) => o.topic);
const off = (one: any) => one.takenOff.filter((o: any) => o.reason !== ELSE).map((o: any) => o.topic);
const back = (one: any) => (one.list === undefined ? [] : on(one).filter((x: string) => !one.list.topics.includes(x)));
const place = (list: any) => `${list.log_id}/${list.list_seq}`;
const marked = (words: any[], topic: string) => words.some((w) => w.topic === topic && w.kind === "follow" && w.wasFollowed);
const named = (list: any) => [...list.taken_off.values()].flat();
type Story = (seen: any[], fault: string) => boolean;
const last = (seen: any[], t: string) => seen.findLast((e) => e.t === t);
const nullStart = (seen: any[], isPending: boolean) => {
  const at = seen.findLastIndex((e) => e.t === "start"); if (at < 0) return false;
  const { disk, follows } = seen[at]; if (!disk.listWasAsked || disk.savedList !== undefined) return false;
  const end = seen.at(-1); if (end.t !== "answer" || end.status !== "changed" || end.call.base !== null || end.call.whole || !end.call.start) return false;
  if (seen.slice(at).some((e) => e.t === "answer" && e !== end)) return false;
  return !end.isAsked && X.some((x) => !end.list.topics.includes(x) && !named(end.list).includes(x) && (isPending ? marked(disk.changes, x) : follows.includes(x) && !disk.changes.some((w: any) => w.topic === x)) && !end.queued.some((n: any) => on(n).includes(x)));
};
const twoTries = (seen: any[]) => {
  const end = seen.at(-1); if (end?.t !== "answer") return undefined;
  const before = seen.slice(0, -1).findLast((e) => e.t === "answer"); if (before === undefined) return undefined;
  const between = seen.slice(seen.indexOf(before) + 1, -1);
  return between.some((e) => e.t === "send" || e.t === "start") ? undefined : { before, end, between };
};
const lower = (e: any) => e.t === "answer" && e.status === "changed" && e.call.base !== null && e.call.base.log_id === e.list.log_id && e.list.list_seq < e.call.base.list_seq && !e.call.start && !e.call.whole;
const FIRST: Record<string, Story> = {
  "1": (seen) => nullStart(seen, true),
  "2": (seen, fault) => {
    if (fault !== "rule 7: an owed sign-in does not go") return false;
    const wrote = seen.findLastIndex((e) => e.t === "written" && back(e.news).length > 0); if (wrote < 0) return false;
    const waits = seen.at(-1).waiting; const late = seen.slice(0).findLast((e) => e.t === "answer");
    return waits.length > 0 && waits.some((n: any) => n.list) && waits.every((n: any) => on(n).length === 0) && late?.status === "changed";
  },
  "3": (seen) => { const two = twoTries(seen); return two !== undefined && two.before.status === "changed" && two.end.status === "changed" && place(two.before.list) === place(two.end.list) && two.end.queued.some((n: any) => on(n).some((x: string) => two.end.waiting.filter((w: any) => on(w).includes(x)).length > 1)); },
  "6": (seen, fault) => { if (!/live copy of the present list is not given/.test(fault)) return false; const end = seen.at(-1); return end.t === "answer" && lower(end) && end.isAsked && !seen.slice(seen.findLastIndex((e) => e.t === "send")).some((e) => e.t === "signIn"); },
};
const SECOND: Record<string, Story> = {
  "1 after a stop": (seen) => nullStart(seen, false),
  "1 without a stop": (seen) => { const two = twoTries(seen); return two !== undefined && two.before.status === "no_list" && two.before.call.base === null && two.end.status === "changed" && !two.between.some((e) => e.t === "whole") && two.between.some((e) => e.t === "written" && e.news.listWasAsked) && !two.end.isAsked; },
  "2 no_list, then stored": (seen) => { const two = twoTries(seen); return two !== undefined && two.before.status === "no_list" && !two.before.call.start && !two.before.call.whole && two.end.status === "stored" && two.end.queued.some((n: any) => n.list); },
  "2 lower changed, then no_list": (seen) => { const at = seen.findLastIndex(lower); if (at < 0) return false; const late = seen.slice(at + 1).find((e) => e.t === "answer"); return late?.status === "no_list" && !seen.slice(at + 1, seen.indexOf(late)).some((e) => e.t === "send" || e.t === "whole"); },
  "2 lower changed twice": (seen, fault) => { const at = seen.findIndex((e, i) => lower(e) && seen.slice(i + 1).find((o) => o.t === "answer")?.status === "changed"); if (at < 0) return false; const late = seen.slice(at + 1).find((e) => e.t === "answer"); return lower(late) && place(late.list) === place(seen[at].list) && !seen.slice(at + 1, seen.indexOf(late)).some((e) => e.t === "send" || e.t === "whole") && /a start goes that nobody owes|live copy of the present/.test(fault) && !seen.slice(seen.indexOf(late) + 1).some((e) => e.t === "answer" || e.t === "signIn"); },
  "3": (seen, fault) => { const at = seen.findLastIndex((e) => e.t === "whole" && e.words === "not-known"); const low = seen.findLastIndex(lower); return low >= 0 && at > low && seen.slice(low, at).some((e) => e.t === "signIn" && e.why === "rights") && !seen.slice(low + 1).some((e) => e.t === "answer" || e.t === "send") && /^rule 6/.test(fault); },
  "4": (seen) => { const two = twoTries(seen); if (two === undefined || two.before.status !== "changed" || two.end.status !== "changed" || two.between.some((e) => e.t === "written")) return false; return two.before.queued.some((n: any) => back(n).length > 0) && two.end.call.start && place(two.before.list) !== place(two.end.list) && two.end.queued.some((n: any) => n.list && on(n).filter((x: string) => two.before.queued.some((b: any) => back(b).includes(x))).length === 0); },
  "5": (seen) => { const end = seen.at(-1); if (end.t !== "answer" || end.status !== "changed" || !end.call.start || end.call.whole || end.isAsked || end.call.base === null || end.call.base.log_id === end.list.log_id) return false; const over = seen.findLastIndex((e) => e.queued.some((n: any) => n.listAskIsOver)); return over >= 0 && end.waiting.some((n: any) => n.listAskIsOver) && !seen.slice(over).some((e) => e.t === "start"); },
  "6": (seen) => { const end = seen.at(-1); return end.queued.some((n: any) => n.list && on(n).some((x: string) => off(n).includes(x))); },
};
const STORIES = head === "first" ? FIRST : SECOND;
const holds = (story: Story, fault: string) => { const seen = log.slice(0, cut ?? log.length); return seen.length > 0 && story(seen, fault); };
const keeps = (order: readonly string[], fault: string, story: Story) => { reset(); const next = playOrder(order); return next.faults[0] === fault && holds(story, fault) ? next.order : undefined; };
const shorten = (order: readonly string[], fault: string, story: Story) => {
  let best = keeps(order, fault, story); if (best === undefined) return undefined;
  for (let isLess = true; isLess; ) { isLess = false;
    for (let size = Math.ceil(best.length / 2); size > 0 && !isLess; size = Math.floor(size / 2)) for (let from = 0; from < best.length && !isLess; from += 1) { const next = keeps(best.filter((_: string, i: number) => i < from || i >= from + size), fault, story); if (next !== undefined && next.length < best.length) { best = next; isLess = true; } }
    for (let a = 0; a < best.length && !isLess; a += 1) for (let b = a + 1; b < best.length && !isLess; b += 1) { const next = keeps(best.filter((_: string, i: number) => i !== a && i !== b), fault, story); if (next !== undefined) { best = next; isLess = true; } } }
  return best;
};
const seed = Number(seedText), steps = Number(stepsText), end = Date.now() + Number(secondsText) * 1000;
const found = new Map<string, { hits: number; seed: number; fault: string; order: readonly string[]; faults: Map<string, number> }>();
let at = seed;
for (; Date.now() < end; at += 1) {
  reset(); const { order, faults } = drawOrder(at, steps); if (faults.length === 0) continue;
  for (const [name, story] of Object.entries(STORIES)) {
    if (!holds(story, faults[0])) continue;
    const old = found.get(name); if (old !== undefined) { old.hits += 1; old.faults.set(faults[0], (old.faults.get(faults[0]) ?? 0) + 1); }
    else found.set(name, { hits: 1, seed: at, fault: faults[0], order, faults: new Map([[faults[0], 1]]) });
  }
}
console.log(`${head}: ${at - seed} orders of ${steps} from seed ${seed}`);
for (const name of Object.keys(STORIES)) {
  const one = found.get(name); if (one === undefined) { console.log(`  ${name}: none`); continue; }
  const short = shorten(one.order, one.fault, STORIES[name]!);
  console.log(`  ${name}: ${one.hits} hits, first seed ${one.seed}/${steps}; ${[...one.faults].map(([f, n]) => `${n} x ${f}`).join("; ")}\n      ${one.fault}\n      ${short === undefined ? "NOT KEPT" : `${short.length}: ${short.join(" > ")}`}`);
}
