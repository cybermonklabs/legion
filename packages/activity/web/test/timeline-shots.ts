import assert from "node:assert/strict";
import { mkdir, stat } from "node:fs/promises";
import { join } from "node:path";

const origin = process.argv[2];
const directory = process.argv[3];
assert(origin, "Supply the activity Vite origin");
assert(directory, "Supply the output directory");
const session = `activity-timeline-shots-${process.pid}`;
const minimumBytes = 20_480;

async function browser(...args: string[]) {
  const child = Bun.spawn(["agent-browser", "--session", session, ...args], {
    stdout: "pipe",
    stderr: "pipe",
  });
  const [out, error, status] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  assert.equal(status, 0, `${args.join(" ")}: ${error || out}`);
  return out.trim();
}

const evaluate = async (script: string): Promise<unknown> =>
  JSON.parse(await browser("eval", script));

const shots = [
  { file: "timeline-1280-many.png", width: 1280, height: 900, query: "?root=DEMO-1&hours=24" },
  { file: "timeline-390-many.png", width: 390, height: 844, query: "?root=DEMO-1&hours=24" },
  { file: "timeline-1280-one.png", width: 1280, height: 900, query: "?root=DEMO-2&hours=24" },
  { file: "timeline-390-one.png", width: 390, height: 844, query: "?root=DEMO-2&hours=24" },
];

await mkdir(directory, { recursive: true });

try {
  for (const { file, width, height, query } of shots) {
    await browser("set", "viewport", String(width), String(height));
    await browser("open", `${origin}/timeline${query}`);
    await browser("wait", "--timeout", "30000", '[data-testid="timeline-result"]');
    await browser("wait", "--timeout", "30000", "canvas");
    // Every lane draws from the same data, so the last row's bar proves the list is drawn.
    await browser(
      "wait",
      "--timeout",
      "30000",
      "--fn",
      'document.querySelectorAll(".activity-lane .lane-plot path").length > 0'
    );
    await browser("wait", "--timeout", "30000", "--fn", "window.scrollY === 0");
    const page = (await evaluate(`(() => {
      const lanes = [...document.querySelectorAll(".activity-lane")];
      return {
        width: innerWidth,
        rows: lanes.length,
        titled: lanes.filter((lane) => lane.innerText.trim().length > 0).length,
        inspector: document.querySelector("#inspector-title") !== null,
        pending: document.querySelector(".loading") !== null,
      };
    })()`)) as {
      width: number;
      rows: number;
      titled: number;
      inspector: boolean;
      pending: boolean;
    };
    assert.equal(page.width, width, `${file}: the viewport is ${page.width} px, not ${width} px`);
    assert.ok(page.rows > 0, `${file}: the page drew no issue row`);
    assert.equal(page.titled, page.rows, `${file}: ${page.rows - page.titled} rows have no text`);
    assert.equal(page.inspector, false, `${file}: the inspector is open`);
    assert.equal(page.pending, false, `${file}: the page is still loading`);
    const path = join(directory, file);
    await browser("screenshot", "--full", "--", path);
    const { size } = await stat(path);
    assert.ok(size > minimumBytes, `${file}: ${size} bytes, under ${minimumBytes}`);
    console.log(`${path}: ${page.rows} rows, ${size} bytes`);
  }
} finally {
  await browser("close");
}
