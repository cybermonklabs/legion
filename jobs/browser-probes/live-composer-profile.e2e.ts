/** @stack real
 * A probe, not a row: where the time of a newline key press goes in a box holding a text of the
 * box's size, as a CPU profile of the page, for the comment box and the live view's box. */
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

for (const box of ["comment", "agent live composer", "message"] as const satisfies readonly Box[]) {
  test(`profile: ${box} newline key on a long text`, async ({ page }) => {
    test.setTimeout(240_000);
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, box);
    await field.evaluate((textarea, value) => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(
        textarea,
        value
      );
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    }, LONG_TEXT);
    await expect(field).toHaveValue(LONG_TEXT);
    const key = sendsOnEnter(box) ? "Shift+Enter" : "Enter";
    for (let warm = 0; warm < 2; warm++) {
      await caret(field, LONG_TEXT.length);
      await field.press(key);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(LONG_TEXT);
    }
    const cdp = await page.context().newCDPSession(page);
    await cdp.send("Profiler.enable");
    await cdp.send("Profiler.setSamplingInterval", { interval: 200 });
    await cdp.send("Profiler.start");
    const pressed: number[] = [];
    for (let press = 0; press < 5; press++) {
      await caret(field, LONG_TEXT.length);
      const started = Date.now();
      await field.press(key);
      await page.evaluate(
        () => new Promise<void>((done) => requestAnimationFrame(() => setTimeout(done, 0)))
      );
      pressed.push(Date.now() - started);
      await field.press("ControlOrMeta+z");
      await expect(field).toHaveValue(LONG_TEXT);
    }
    const { profile } = (await cdp.send("Profiler.stop")) as {
      profile: { nodes: ProfileNode[]; samples: number[]; timeDeltas: number[] };
    };
    const byNode = new Map(profile.nodes.map((node) => [node.id, node]));
    const self = new Map<string, number>();
    profile.samples.forEach((id, index) => {
      const frame = byNode.get(id)?.callFrame;
      const name = `${frame?.functionName || "(anonymous)"} ${(frame?.url ?? "").split("/").pop()}:${frame?.lineNumber ?? 0}`;
      self.set(name, (self.get(name) ?? 0) + (profile.timeDeltas[index] ?? 0) / 1000);
    });
    const top = [...self.entries()]
      .sort((one, two) => two[1] - one[1])
      .slice(0, 40)
      .map(([name, ms]) => `${Math.round(ms)} ms ${name}`);
    console.log(`PROFILE ${box} presses ${JSON.stringify(pressed)}\n${top.join("\n")}`);
  });
}
