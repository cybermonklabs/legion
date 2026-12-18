/** @stack real
 * A probe, not a row: where each newline key press goes in the live view's box and the comment
 * box after a load of the box's size, press by press, as the timing row presses: no warm-up,
 * ten presses at the text's end, each undone. Pass 1 measures only; pass 2 takes a trace of the
 * page's main thread and a CPU profile around each press. */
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

for (const box of ["agent live composer", "comment"] as const satisfies readonly Box[]) {
  for (const traced of [false, true]) {
    test(`press trace: ${box} ${traced ? "traced" : "plain"}`, async ({ page }) => {
      test.setTimeout(400_000);
      const world = await seedWritingBoxes();
      const { field } = await openBox(page, world, box);
      const key = sendsOnEnter(box) ? "Shift+Enter" : "Enter";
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
      const cdp = traced ? await page.context().newCDPSession(page) : undefined;
      if (cdp) {
        await cdp.send("Profiler.enable");
        await cdp.send("Profiler.setSamplingInterval", { interval: 100 });
      }
      let collected: TraceEvent[] = [];
      cdp?.on("Tracing.dataCollected", (data: { value: TraceEvent[] }) => {
        collected.push(...data.value);
      });
      const lines: string[] = [];
      for (let press = 1; press <= 10; press++) {
        await caret(field, LONG_TEXT.length);
        collected = [];
        if (cdp) {
          await cdp.send("Tracing.start", {
            traceConfig: {
              includedCategories: [
                "devtools.timeline",
                "disabled-by-default-devtools.timeline",
                "v8",
                "v8.execute",
                "blink.user_timing",
                "blink_gc",
              ],
              recordMode: "recordAsMuchAsPossible",
            },
            transferMode: "ReportEvents",
          });
          await cdp.send("Profiler.start");
        }
        await field.press(key);
        await expect
          .poll(() =>
            page.evaluate(
              () => (window as unknown as { __rec: { shown: number[] } }).__rec.shown.length
            )
          )
          .toBe(press);
        if (cdp) {
          const { profile } = (await cdp.send("Profiler.stop")) as {
            profile: { nodes: ProfileNode[]; samples: number[]; timeDeltas: number[] };
          };
          const done = new Promise<void>((resolve) => cdp.once("Tracing.tracingComplete", () => resolve()));
          await cdp.send("Tracing.end");
          await done;
          const events = collected;
          const byNode = new Map(profile.nodes.map((node) => [node.id, node]));
          const self = new Map<string, number>();
          profile.samples.forEach((id, index) => {
            const frame = byNode.get(id)?.callFrame;
            const name = `${frame?.functionName || "(anonymous)"} ${(frame?.url ?? "").split("/").pop()}:${frame?.lineNumber ?? 0}`;
            self.set(name, (self.get(name) ?? 0) + (profile.timeDeltas[index] ?? 0) / 1000);
          });
          const js = [...self.entries()]
            .filter(([name]) => !name.startsWith("(idle)"))
            .sort((one, two) => two[1] - one[1])
            .slice(0, 12)
            .map(([name, ms]) => `${ms.toFixed(1)}ms ${name}`)
            .join(" | ");
          const main = new Map<string, number>();
          const threads = new Map<string, number>();
          for (const event of events) {
            if (event.ph !== "X" || event.dur === undefined) continue;
            const thread = `${event.pid}:${event.tid}`;
            if (event.name === "RunTask") threads.set(thread, (threads.get(thread) ?? 0) + event.dur);
          }
          const busiest = [...threads.entries()].sort((one, two) => two[1] - one[1])[0]?.[0];
          for (const event of events) {
            if (event.ph !== "X" || event.dur === undefined) continue;
            if (`${event.pid}:${event.tid}` !== busiest) continue;
            if (!KINDS.includes(event.name) && event.name !== "RunTask") continue;
            main.set(event.name, (main.get(event.name) ?? 0) + event.dur / 1000);
          }
          const timeline = [...main.entries()]
            .sort((one, two) => two[1] - one[1])
            .map(([name, ms]) => `${name} ${ms.toFixed(1)}`)
            .join(", ");
          lines.push(`press ${press} MAIN ${timeline}\n  JS ${js}`);
        }
        await field.press("ControlOrMeta+z");
        await expect(field).toHaveValue(LONG_TEXT);
      }
      const record = await page.evaluate(
        () => (window as unknown as { __rec: { pressed: number[]; shown: number[] } }).__rec
      );
      const answers = record.shown.map((at, index) => Math.round(at - (record.pressed[index] ?? at)));
      console.log(
        `PRESS_TRACE ${box} ${traced ? "traced" : "plain"} answers ${JSON.stringify(answers)}\n${lines.join("\n")}`
      );
    });
  }
}
