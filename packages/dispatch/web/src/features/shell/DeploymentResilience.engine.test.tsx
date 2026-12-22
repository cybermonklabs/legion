import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { act, render } from "@testing-library/react";
import { plugin } from "bun";

import { nextFrame } from "../../__tests__/frames";
import { DeploymentResilience } from "./DeploymentResilience";

// What this file watches: whether the headless Markdown engine's module loads. `--parallel` implies
// `--isolate`, so this file loads it at most once, and no module this file imports loads it at
// startup. The plugin is registered as the file loads, before its one row, so it sees that load
// whenever the row makes it.
const loads: string[] = [];
plugin({
  name: "markdown engine loads",
  setup(build) {
    build.onLoad({ filter: /\/proof-editor\/src\/lib-headless\.ts$/ }, ({ path }) => {
      loads.push(path);
      // An `onLoad` cannot hand the load back to Bun, so it reads the file itself, and Bun picks
      // the loader from the extension (`__tests__/hold-lazy-loads.ts` says the same).
      return { contents: readFileSync(path, "utf8") };
    });
  },
});

// A tab whose build a deploy retired reloads on the first chunk it can no longer fetch
// (`installChunkFailureRecovery`), so this component loads no chunk ahead of a deploy: the shell
// starts the Markdown engine's load only on a route whose first screen draws Markdown (`main.tsx`,
// `app.tsx`), and a page that draws none downloads none of it.
test("starts no Markdown engine load at startup", async () => {
  const view = render(<DeploymentResilience />);
  try {
    await act(async () => {
      await nextFrame();
      await nextFrame();
      // A load the component started reaches the plugin within a few tasks.
      await Bun.sleep(50);
    });
    expect(loads).toEqual([]);
  } finally {
    view.unmount();
  }
});
