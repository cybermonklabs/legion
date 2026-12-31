import { expect, jest, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import { type ReactNode, useState } from "react";
import * as later from "./zz-later";
import * as keep from "./zz-keep";
import * as main from "./zz-main";
import * as pressed from "./zz-pressed";
const V = { main, keep, pressed, later } as const;
type Hook = typeof main;
const RUNS = Number(process.env.ZZ_RUNS ?? 3000);
const FROM = Number(process.env.ZZ_FROM ?? 0);
type By = "mouse" | "touch" | "key";
type Step = { kind: "answer" | "kept" | "cancel" | "idle" | "row" | "back" | "late"; by: By; x: number; gap: number; lands: number; leaves: number; draw: number; id: number; next: number };
function rng(seed: number) {
  let s = seed >>> 0;
  return () => {
    s = (s + 0x6d2b79f5) >>> 0;
    let t = s;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}
function play(hook: Hook, steps: readonly Step[]) {
  type G = { form: ReturnType<Hook["useAskSubmitGuard"]>; kept: ReturnType<Hook["useAskSubmitGuard"]> };
  const guards = new Map<string, G>();
  let setShown: (id: string | undefined) => void = () => {};
  let setRows: (n: number) => void = () => {};
  function Card({ id }: { id: string }): ReactNode {
    guards.set(id, { form: hook.useAskSubmitGuard(id), kept: hook.useAskSubmitGuard(id) });
    return null;
  }
  function Row({ id }: { id: string }): ReactNode {
    hook.useItemPress(id);
    return null;
  }
  function Page(): ReactNode {
    hook.useNotedPresses();
    const [id, setId] = useState<string | undefined>("q0");
    const [rows, setN] = useState(0);
    setShown = setId;
    setRows = setN;
    return (
      <>
        {id === undefined ? null : <Card id={id} key={id} />}
        {Array.from({ length: rows }, (_, n) => <Row id={`p${n}`} key={`p${n}`} />)}
      </>
    );
  }
  const added: [string, EventListenerOrEventListenerObject][] = [];
  const add = window.addEventListener;
  window.addEventListener = ((type: string, fn: EventListenerOrEventListenerObject, o?: unknown) => {
    added.push([type, fn]);
    add.call(window, type, fn, o as never);
  }) as typeof window.addEventListener;
  const view = render(<QueryClientProvider client={new QueryClient()}><Page /></QueryClientProvider>);
  const now = () => performance.now();
  const go_ = (ms: number) => { if (ms >= 1) act(() => { jest.advanceTimersByTime(ms); }); };
  const events: { at: number; fn: () => void }[] = [];
  const at_ = (fn: () => void, ms: number) => { events.push({ at: now() + ms, fn }); };
  const wait = (ms: number) => {
    const end = now() + ms;
    for (;;) {
      const next = events.filter((one) => one.at <= end + 0.001).sort((a, b) => a.at - b.at)[0];
      if (next === undefined) break;
      events.splice(events.indexOf(next), 1);
      go_(Math.round(next.at - now()));
      next.fn();
    }
    go_(Math.round(end - now()));
  };
  wait(3000);
  const same = (a: { x: number; key: string } | undefined, b: { x: number; key: string }, by: By) =>
    a !== undefined && (by === "key" ? a.key === b.key : Math.abs(a.x - b.x) <= (by === "touch" ? 100 : 24));
  let item: string | undefined = "q0";
  let turn = 0;
  let opened: { at: number; by: { x: number; key: string } | undefined; since: { x: number; key: string }[]; own: boolean; cancel: boolean; back: boolean } = { at: -1e9, by: undefined, own: false, cancel: false, back: false, since: [] };
  let rows = 0;
  const presses: { x: number; key: string }[] = [];
  const show = (id: string | undefined, by?: { x: number; key: string }, back = false) => {
    turn += 1;
    act(() => setShown(id));
    item = id;
    opened = { at: now(), by, own: false, cancel: false, back, since: by === undefined ? [] : presses.slice(presses.indexOf(by)) };
  };
  const log: string[] = [];
  const unread: string[] = [];
  let afterCancel = 0;
  let ownRefused = 0;
  for (const step of steps) {
    wait(step.gap);
    if (step.kind === "late") { rows += 1; act(() => setRows(rows)); continue; }
    if (step.kind === "back") { if (item !== undefined) show(undefined); continue; }
    const key = step.by === "key";
    const name = step.x % 9 === 0 ? "k" : "Enter";
    const event = new Event(key ? "keydown" : "pointerdown", { bubbles: true });
    Object.assign(event, key ? { ctrlKey: true, key: name, metaKey: false, repeat: false } : { clientX: step.x, clientY: 0, isPrimary: true, pointerType: step.by });
    act(() => { window.dispatchEvent(event); });
    const here = { key: name, x: step.x };
    presses.push(here);
    opened.since.push(here);
    if (step.kind === "row") {
      if (item === undefined) {
        const mine = turn;
        if (step.draw === 0) show(`q${step.id}`, here);
        else at_(() => { if (turn === mine) show(`q${step.id}`, here); }, step.draw);
      }
      continue;
    }
    if (step.kind === "idle" || item === undefined) continue;
    const top = item;
    const guard = guards.get(top);
    if (step.kind === "cancel") { act(() => guard?.form.cancelled()); opened.cancel = true; continue; }
    let went = false;
    act(() => {
      if (step.kind === "answer") guard?.form.guard(() => { went = true; });
      else guard?.kept.press(() => { went = true; });
    });
    log.push(`${top}:${went ? 1 : 0}`);
    const comesBackAlone = opened.back && opened.since.length === 2;
    if (!went && comesBackAlone && !opened.cancel) ownRefused += 1;
    if (!went) continue;
    if (!opened.own && !comesBackAlone && opened.by !== undefined && now() - opened.at < 1000 && same(opened.by, here, step.by) && opened.since.every((one) => same(opened.by, one, step.by)))
      if (opened.cancel) afterCancel += 1;
      else unread.push(`${top} at ${step.x}`);
    opened.own = true;
    const mine = turn;
    at_(() => act(() => guard?.form.release()), step.lands);
    if (step.leaves >= 0) {
      const go = () => {
        if (turn !== mine) return;
        show(undefined);
        const after = turn;
        if (step.next >= 0) at_(() => { if (turn === after) show(`q${step.next}`, here, `q${step.next}` === top); }, step.draw);
      };
      if (step.leaves === 0) go();
      else at_(go, step.leaves);
    }
  }
  wait(8000);
  view.unmount();
  window.addEventListener = add;
  for (const [type, fn] of added) window.removeEventListener(type, fn, true);
  return { afterCancel, log, ownRefused, unread };
}
function steps(r: () => number, by: By): Step[] {
  const pick = <T,>(l: readonly T[]) => l[Math.floor(r() * l.length)] as T;
  const spread = by === "touch" ? 260 : 65;
  return Array.from({ length: 3 + Math.floor(r() * 6) }, () => ({
    by,
    draw: pick([16, 16, 100, 300, 1500]),
    gap: pick([60, 100, 150, 200, 300, 500, 700, 950, 1100, 1600, 2900]),
    id: pick([0, 0, 1, 2]),
    kind: pick(["answer", "answer", "answer", "answer", "kept", "cancel", "idle", "row", "row", "row", "back", "late"] as const),
    lands: pick([0, 100, 400, 1600, 3000]),
    leaves: pick([-1, 0, 0, 0, 200, 900]),
    next: pick([-1, -1, 0, 1, 2]),
    x: 270 + Math.floor(r() * spread),
  }));
}
test("items opened again", () => {
  jest.useFakeTimers();
  const out: Record<string, unknown> = {};
  for (const by of ["mouse", "touch", "key"] as const) {
    const base = Array.from({ length: RUNS }, (_, n) => play(main, steps(rng(FROM + n + 1), by)));
    for (const [name, hook] of Object.entries(V)) {
      const c = { "main refuses, this sends": 0, "main sends, this refuses": 0, "opened, unread, sent": 0, "same after its own Cancel": 0, "own Retry refused": 0, same: 0, sends: 0 };
      let sample = "";
      for (let seed = 1; seed <= RUNS; seed += 1) {
        const list = steps(rng(FROM + seed), by);
        const b = play(hook as Hook, list);
        const a = base[seed - 1]?.log ?? [];
        c.sends += b.log.filter((one) => one.endsWith(":1")).length;
        c["opened, unread, sent"] += b.unread.length;
        c["same after its own Cancel"] += b.afterCancel;
        c["own Retry refused"] += b.ownRefused;
        const n = a.findIndex((one, at) => one !== b.log[at]);
        if (n === -1) c.same += 1;
        else if (a[n]?.endsWith(":1")) c["main sends, this refuses"] += 1;
        else c["main refuses, this sends"] += 1;
        if (sample === "" && (b.unread.length > 0 || (n !== -1 && a[n]?.endsWith(":0")))) sample = JSON.stringify({ seed, unread: b.unread, a, b: b.log, list });
      }
      out[`${by} ${name}`] = c;
      if (name === "later" && sample !== "") out[`${by} ${name} sample`] = sample;
    }
  }
  console.log(`REOPEN ${JSON.stringify(out, null, 1)}`);
  expect(RUNS).toBeGreaterThan(0);
}, 800_000);
