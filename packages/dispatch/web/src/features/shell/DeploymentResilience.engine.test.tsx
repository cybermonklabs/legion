import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { act, render } from "@testing-library/react";
import { plugin } from "bun";

import { nextFrame } from "../../__tests__/frames";
import { DeploymentResilience } from "./DeploymentResilience";

const loads: string[] = [];
plugin({
  name: "markdown engine loads",
  setup(build) {
    build.onLoad({ filter: /\/proof-editor\/src\/lib-headless\.ts$/ }, ({ path }) => {
      loads.push(path);
      return { contents: readFileSync(path, "utf8") };
    });
  },
});

test("starts no Markdown engine load at startup", async () => {
  const view = render(<DeploymentResilience />);
  try {
    await act(async () => {
      await nextFrame();
      await nextFrame();
      await Bun.sleep(50);
    });
    expect(loads).toEqual([]);
  } finally {
    view.unmount();
  }
});
