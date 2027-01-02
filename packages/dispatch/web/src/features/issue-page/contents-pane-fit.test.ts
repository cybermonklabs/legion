import { expect, test } from "bun:test";

import { computeContentsPaneFit } from "./contents-pane-fit";

test("Contents keeps the reading body at 600 pixels after the rail and both insets", () => {
  const fit = (frameWidth: number) =>
    computeContentsPaneFit({ frameWidth, insetPx: 21, railWidth: 49, remPx: 14 });

  expect(fit(970)).toEqual({ stands: false, width: 280 });
  expect(fit(971)).toEqual({ stands: true, width: 280 });
});

test("Contents follows the allocated frame rather than the full window", () => {
  const fit = (frameWidth: number) =>
    computeContentsPaneFit({ frameWidth, insetPx: 24, railWidth: 56, remPx: 16 });

  expect(fit(1023)).toEqual({ stands: false, width: 280 });
  expect(fit(1024)).toEqual({ stands: true, width: 280 });
  expect(fit(1180)).toEqual({ stands: true, width: 295 });
  expect(fit(1920)).toEqual({ stands: true, width: 420 });
});
