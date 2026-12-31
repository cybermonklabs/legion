import { expect, jest, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import { type ReactNode, useState } from "react";
import * as keep from "./zz-keep";
import * as later from "./zz-later";
import * as main from "./zz-main";
import * as pressed from "./zz-pressed";
type Hook = typeof main;
const V: Record<string, Hook> = { main, b596dcbe: keep as Hook, "847b875d": pressed as Hook, candidate: later as Hook };
type Button = "answer" | "reply" | "approve" | "cancel" | "retry" | "discard" | "none";
type Step =
  | { t: number; x: number | string; on?: string; button?: Button; by?: "touch" }
  | { t: number; show: string[] }
  | { t: number; land: string };
const p = (t: number, x: number | string, on?: string, button: Button = "answer"): Step => ({ button, on, t, x });
const f = (t: number, x: number, on?: string, button: Button = "answer"): Step => ({ button, by: "touch", on, t, x });
const s = (t: number, ...show: string[]): Step => ({ show, t });
const l = (t: number, land: string): Step => ({ land, t });
function play(hook: Hook, first: string[], steps: readonly Step[]): string {
  const cards = new Map<string, { form: ReturnType<Hook["useAskSubmitGuard"]>; other: ReturnType<Hook["useAskSubmitGuard"]>; row: ReturnType<Hook["useItemPress"]> }>();
  let set: (ids: string[]) => void = () => {};
  function Card({ id }: { id: string }): ReactNode {
    cards.set(id, { form: hook.useAskSubmitGuard(id), other: hook.useAskSubmitGuard(id), row: hook.useItemPress(id) });
    return null;
  }
  function Page(): ReactNode {
    hook.useNotedPresses();
    const [ids, setIds] = useState(first);
    set = setIds;
    return ids.map((id) => <Card id={id} key={id} />);
  }
  const added: [string, EventListenerOrEventListenerObject][] = [];
  const add = window.addEventListener;
  window.addEventListener = ((type: string, fn: EventListenerOrEventListenerObject, o?: unknown) => {
    added.push([type, fn]);
    add.call(window, type, fn, o as never);
  }) as typeof window.addEventListener;
  const view = render(<QueryClientProvider client={new QueryClient()}><Page /></QueryClientProvider>);
  act(() => { jest.advanceTimersByTime(5000); });
  const zero = performance.now();
  const sent: string[] = [];
  const landing = new Map<string, () => void>();
  for (const step of steps) {
    const ms = Math.round(zero + step.t - performance.now());
    if (ms > 0) act(() => { jest.advanceTimersByTime(ms); });
    if ("show" in step) { act(() => set(step.show)); continue; }
    if ("land" in step) { act(() => landing.get(step.land)?.()); continue; }
    const key = typeof step.x === "string";
    const event = new Event(key ? "keydown" : "pointerdown", { bubbles: true });
    Object.assign(event, key ? { ctrlKey: step.x === "Ctrl+Enter", key: String(step.x).replace("Ctrl+", ""), metaKey: false, repeat: false } : { clientX: step.x, clientY: 0, isPrimary: true, pointerType: step.by ?? "mouse" });
    act(() => { window.dispatchEvent(event); });
    const { on } = step;
    if (on === undefined || step.button === "none") continue;
    const card = cards.get(on);
    if (card === undefined) throw new Error(`${on} is not there`);
    const go = (word: string) => () => { sent.push(word); landing.set(on, card.form.release); };
    act(() => {
      if (step.button === "answer") card.form.guard(go(on));
      if (step.button === "approve") card.other.guard(go(`${on}!`));
      if (step.button === "reply") card.other.press(go(on));
      if (step.button === "cancel") card.form.cancelled();
      if (step.button === "retry") card.row.press(go(on));
      if (step.button === "discard") card.row.cancel(go(`-${on}`));
    });
  }
  view.unmount();
  window.addEventListener = add;
  for (const [type, fn] of added) window.removeEventListener(type, fn, true);
  return sent.join(" ") || "nothing";
}
const LIST: [string, string[], Step[], string][] = [
  ["10470-1 double click, then again a second later", ["A"], [p(0, 300, "A"), s(10, "B"), p(150, 300, "B"), p(1150, 300, "B")], "A B"],
  ["10470-2 a click 60 px away", ["A"], [p(0, 300, "A"), s(10, "B"), p(150, 360, "B")], "A B"],
  ["10470-3 a refused click between", ["A"], [p(0, 300, "A"), s(10, "B"), p(150, 277, "B"), p(300, 302, "B")], "A"],
  ["10470-4 slow click sends B, C stays", ["A"], [p(0, 300, "A"), s(10, "B"), p(2000, 320, "B"), s(2010, "C"), p(2150, 330, "C")], "A B"],
  ["10470-5 both stay, slow answer", ["A", "B"], [p(0, 300, "A"), p(1500, 300, "A"), l(1600, "A"), s(1600, "B"), p(1700, 300, "B")], "A"],
  ["10470-6 finger, a refused tap between", ["A"], [f(0, 300, "A"), s(10, "B"), f(200, 210, "B"), f(400, 312, "B")], "A"],
  ["10470-7 finger, an option before", ["A"], [f(0, 100, "A", "none"), f(2000, 190, "A"), s(2010, "B"), f(2200, 210, "B")], "A"],
  ["stay-1 Retry at once on an item that stayed", ["A"], [p(0, 300, "A"), l(100, "A"), p(250, 300, "A")], "A A"],
  ["stay-2 Retry at once, refused after 2 s", ["A"], [p(0, 300, "A"), l(2000, "A"), p(2150, 300, "A")], "A A"],
  ["row-1 Retry refused after 150 ms, row back", ["R"], [p(0, 300, "R", "retry"), s(10), s(150, "R"), p(350, 300, "R", "retry")], "R R"],
  ["row-2 Retry refused after 2 s, row back", ["R"], [p(0, 300, "R", "retry"), s(10), s(2000, "R"), p(2150, 300, "R", "retry")], "R R"],
  ["row-3 three Retries, each refused", ["R"], [p(0, 300, "R", "retry"), s(10), s(150, "R"), p(350, 300, "R", "retry"), s(360), s(500, "R"), p(700, 300, "R", "retry")], "R R R"],
  ["row-4 Retry, back, Discard at the spot", ["R"], [p(0, 300, "R", "retry"), s(10), s(150, "R"), p(350, 300, "R", "discard")], "R"],
  ["row-5 Retry, second press on the next row", ["R", "S"], [p(0, 300, "R", "retry"), s(10, "S"), p(150, 300, "S", "retry")], "R"],
  ["row-6 Retry with Enter, row back", ["R"], [p(0, "Enter", "R", "retry"), s(10), s(150, "R"), p(350, "Enter", "R", "retry")], "R R"],
  ["again-1 opened again by a click, second click", ["A"], [p(0, 300, "A"), s(10), p(1500, 310), s(1510, "A"), p(1710, 310, "A")], "A"],
  ["again-2 the same, a second later", ["A"], [p(0, 300, "A"), s(10), p(1500, 310), s(1510, "A"), p(1710, 310, "A"), p(2560, 310, "A")], "A A"],
  ["again-3 clicks at 320 and 277 before", ["A"], [p(0, 300, "A"), s(10), p(1500, 320), p(3000, 277), p(4500, 340), s(4510, "A"), p(4710, 340, "A")], "A"],
  ["again-4 first answer lands after", ["A"], [p(0, 300, "A"), s(10), p(500, 310), s(510, "A"), l(600, "A"), p(700, 310, "A")], "A"],
  ["again-5 Reply, back, scrolls, second tap on Approve", ["A"], [f(0, 300, "A", "reply"), s(500), f(1000, 380), f(1700, 290), f(2500, 360), s(2510, "A"), f(2700, 360, "A", "approve")], "A"],
  ["again-6 with Enter", ["A"], [p(0, "Enter", "A"), s(10), p(1500, "Enter"), s(1510, "A"), p(1700, "Enter", "A")], "A"],
  ["again-7 opened again by a click elsewhere, then Answer", ["A"], [p(0, 300, "A"), s(10), p(1500, 600), s(1510, "A"), p(1700, 300, "A")], "A A"],
  ["open-1 after an old Cancel", ["A"], [p(0, 277, "A", "cancel"), s(10), p(1100, 300), s(1110, "B"), p(1250, 277, "B"), p(1400, 302, "B")], "nothing"],
  ["open-2 after a send just before", ["A"], [p(0, 276, "A"), s(10), p(600, 281), s(610, "B"), p(750, 271, "B"), p(900, 305, "B")], "A"],
  ["open-3 a late row, Cancel before", ["A"], [p(0, 300, "A", "cancel"), s(10), p(600, 300), s(610, "B"), p(800, 277, "B"), s(1100, "B", "R"), p(1200, 302, "B")], "nothing"],
  ["open-4 a late row, nothing before", ["A"], [s(10), p(600, 300), s(610, "B"), p(800, 277, "B"), s(1100, "B", "R"), p(1200, 302, "B")], "nothing"],
  ["open-5 double click on a row, third click", ["A"], [s(10), p(100, 300), p(250, 322), s(400, "B"), p(450, 290, "B")], "nothing"],
  ["open-6 slow clicks while B loads", ["A"], [p(0, 309, "A"), s(10), p(1600, 311), p(2700, 288), s(2900, "B"), p(3800, 323, "B")], "A"],
  ["open-7 B comes late", ["A"], [p(0, 300, "A"), p(150, 280), s(160), s(3000, "B"), p(3100, 312, "B")], "A"],
  ["open-8 another key between", ["A"], [p(0, "Enter", "A"), s(10, "B"), p(150, "Tab"), p(300, "Enter", "B")], "A B"],
  ["cost-1 also a click on the empty spot, row back", ["R"], [p(0, 300, "R", "retry"), s(10), p(80, 300), s(150, "R"), p(350, 300, "R", "retry"), p(1200, 300, "R", "retry")], "R R"],
  ["10398-4 Retry at 150, 300, 450, each refused", ["A"], [p(0, 300, "A"), l(50, "A"), p(150, 300, "A"), l(200, "A"), p(300, 300, "A"), l(350, "A"), p(450, 300, "A")], "A A A A"],
  ["10398-6 row back, Retry, then the next row at the spot", ["A", "B"], [p(0, 300, "A", "retry"), s(10, "B"), s(150, "A", "B"), p(350, 300, "A", "retry"), s(360, "B"), p(450, 300, "B", "retry")], "A A"],
  ["10398-6b the same, refused after 2 s", ["A", "B"], [p(0, 300, "A", "retry"), s(10, "B"), s(2000, "A", "B"), p(2200, 300, "A", "retry"), s(2210, "B"), p(2300, 300, "B", "retry")], "A A"],
  ["10398-7 as 6, a click on the empty spot between", ["A", "B"], [p(0, 300, "A", "retry"), s(10, "B"), p(80, 300), s(150, "A", "B"), p(350, 300, "A", "retry"), p(450, 300, "B", "retry")], "A"],
  ["10398-7b the same, refused after 2 s", ["A", "B"], [p(0, 300, "A", "retry"), s(10, "B"), p(1500, 300), s(2000, "A", "B"), p(2200, 300, "A", "retry"), p(2300, 300, "B", "retry")], "A"],
  ["10398-9 300, 320, 290 on the next", ["A"], [p(0, 300, "A"), s(10, "B"), p(150, 320, "B"), p(300, 290, "B")], "A"],
  ["10398-10 Cancel, then the send that it uncovers", ["A"], [p(0, 300, "A", "cancel"), p(200, 300, "A"), p(1100, 300, "A")], "A"],
  ["10398-13 row back, with Ctrl+Enter", ["A"], [p(0, "Ctrl+Enter", "A", "retry"), s(10), s(150, "A"), p(350, "Ctrl+Enter", "A", "retry")], "A A"],
  ["known-1 a click lands on B's own Cancel", ["A"], [s(10), p(600, 300), s(610, "B"), p(800, 277, "B", "cancel"), p(1000, 302, "B")], "nothing"],
];
test("one list", () => {
  jest.useFakeTimers();
  const wrong: Record<string, string[]> = {};
  const rows = LIST.map(([name, first, steps, wanted]) => {
    const got = Object.entries(V).map(([version, hook]) => {
      const one = play(hook, first, steps);
      if (one !== wanted) (wrong[version] ??= []).push(name);
      return one === wanted ? "ok" : `**${one}**`;
    });
    return `| ${name} | ${wanted} | ${got.join(" | ")} |`;
  });
  console.log(`LIST\n| Order | Sent | ${Object.keys(V).join(" | ")} |\n|---|---|---|---|---|---|\n${rows.join("\n")}\nWRONG ${JSON.stringify(wrong, null, 1)}`);
  expect(rows.length).toBe(LIST.length);
});
