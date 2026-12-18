/** @stack real
 * A probe, not a row: a CPU profile of each newline key press in the live view's box after a
 * load of the box's size, as the timing row presses, with the source around its hottest page
 * functions. */
import { expect, test } from "./textarea-list-test";
import { type Box, caret, openBox, sendsOnEnter } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

const LONG_BLOCK = "\n  *\n   > - -\n\ta\n\t1)";
const LONG_BLOCKS = LONG_BLOCK.repeat(Math.floor((31_990 - "* a".length) / LONG_BLOCK.length));
const LONG_TEXT = `* ${"a".repeat(31_990 - "* ".length - LONG_BLOCKS.length)}${LONG_BLOCKS}`;

interface ProfileNode {
  id: number;
  callFrame: { functionName: string; url: string; lineNumber: number };
}
interface TraceEvent {
  name: string;
  ph: string;
  ts: number;
  dur?: number;
  tid: number;
  pid: number;
  cat: string;
}

const KINDS = [
  "EventDispatch",
  "FunctionCall",
  "TimerFire",
  "FireAnimationFrame",
  "UpdateLayoutTree",
  "Layout",
  "PrePaint",
  "Paint",
  "Layerize",
  "Commit",
  "MinorGC",
  "MajorGC",
  "V8.GC_SCAVENGER",
  "BlinkGC.AtomicPhase",
  "v8.compile",
  "V8.CompileCode",
  "HitTest",
  "ScheduleStyleRecalculation",
  "InvalidateLayout",
  "RunMicrotasks",
  "v8.run",
];

for (const round of [1, 2, 3]) {
  test(`press profile: agent live composer round ${round}`, async ({ page }) => {
    test.setTimeout(400_000);
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "agent live composer");
    await field.evaluate((textarea) => {
      const record = { pressed: [] as number[], shown: [] as number[] };
      (window as unknown as { __rec: typeof record }).__rec = record;
      let pressed = false;
      window.addEventListener(
        "keydown",
        (event) => {
          if (event.key !== "Enter" || event.target !== textarea) return;
          record.pressed.push(event.timeStamp);
          pressed = true;
        },
        { capture: true }
      );
      textarea.addEventListener("input", () => {
        if (!pressed) return;
        pressed = false;
        requestAnimationFrame(() => setTimeout(() => record.shown.push(performance.now()), 0));
      });
    });
    await field.evaluate((textarea, value) => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(
        textarea,
        value
      );
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    }, LONG_TEXT);
    await expect(field).toHaveValue(LONG_TEXT);
    const cdp = await page.context().newCDPSession(page);
    await cdp.send("Profiler.enable");
    await cdp.send("Profiler.setSamplingInterval", { interval: 100 });
    const lines: string[] = [];
    const hot = new Map<string, { url: string; line: number; column: number; ms: number }>();
    for (let press = 1; press <= 10; press++) {
      await caret(field, LONG_TEXT.length);
      await cdp.send("Profiler.start");
      await field.press("Shift+Enter");
      await expect
        .poll(() =>
          page.evaluate(
            () => (window as unknown as { __rec: { shown: number[] } }).__rec.shown.length
          )
        )
        .toBe(press);
      const { profile } = (await cdp.send("Profiler.stop")) as {
        profile: {
          nodes: (ProfileNode & { callFrame: { columnNumber: number } })[];
          samples: number[];
          timeDeltas: number[];
        };
      };
      const byNode = new Map(profile.nodes.map((node) => [node.id, node]));
      const self = new Map<string, number>();
      profile.samples.forEach((id, index) => {
        const frame = byNode.get(id)?.callFrame;
        const file = (frame?.url ?? "").split("/").pop();
        const name = `${frame?.functionName || "(anonymous)"} ${file}:${frame?.lineNumber ?? 0}:${frame?.columnNumber ?? 0}`;
        const ms = (profile.timeDeltas[index] ?? 0) / 1000;
        self.set(name, (self.get(name) ?? 0) + ms);
        if (frame !== undefined && frame.url.includes("/assets/")) {
          const known = hot.get(name) ?? { url: frame.url, line: frame.lineNumber, column: frame.columnNumber, ms: 0 };
          known.ms += ms;
          hot.set(name, known);
        }
      });
      const js = [...self.entries()]
        .filter(([name]) => !name.startsWith("(idle)"))
        .sort((one, two) => two[1] - one[1])
        .slice(0, 14)
        .map(([name, ms]) => `${ms.toFixed(1)}ms ${name}`)
        .join(" | ");
      lines.push(`press ${press} JS ${js}`);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(LONG_TEXT);
    }
    const record = await page.evaluate(
      () => (window as unknown as { __rec: { pressed: number[]; shown: number[] } }).__rec
    );
    const answers = record.shown.map((at, index) => Math.round(at - (record.pressed[index] ?? at)));
    const top = [...hot.entries()].sort((one, two) => two[1].ms - one[1].ms).slice(0, 10);
    const snippets: string[] = [];
    for (const [name, at] of top) {
      const text = await page.evaluate(async (url) => (await fetch(url)).text(), at.url);
      const line = text.split("\n")[at.line] ?? "";
      snippets.push(`${at.ms.toFixed(1)}ms ${name}: ${line.slice(Math.max(0, at.column - 80), at.column + 400)}`);
    }
    console.log(
      `PRESS_PROFILE round ${round} answers ${JSON.stringify(answers)}\n${lines.join("\n")}\nHOT\n${snippets.join("\n")}`
    );
  });
}
