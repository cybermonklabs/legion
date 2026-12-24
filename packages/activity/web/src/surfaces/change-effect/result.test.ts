import { expect, test } from "bun:test";
import { createElement, createRef } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { compare } from "../../../../server/surfaces/change-effect/method";
import { beforeChangeCase } from "../../../../server/surfaces/change-effect/test-case";
import { EffectResult } from "./result";

function cells(html: string, label: string) {
  const row = html.match(new RegExp(`<th scope="row"[^>]*>${label}</th>(.*?)</tr>`))?.[1] ?? "";
  return [...row.matchAll(/<td[^>]*>([^<]*)<\/td>/g)].map((match) => match[1]);
}

test("a window that was not read shows its counts as unknown, not as zero", () => {
  const result = compare(beforeChangeCase, {
    baseline: { total: 20, failed: 0, samples: Array.from({ length: 20 }, () => 60_000) },
    comparison: { total: null, failed: null, samples: [] },
    destination: {
      state: "unknown",
      revision: null,
      at: null,
      detail: "No matching receipt in the selected source.",
      href: null,
    },
    changes: [],
    containment: null,
    criteriaRecord: { verified: false, detail: "The reader set these criteria." },
    coverage: [],
  });
  const html = renderToStaticMarkup(
    createElement(EffectResult, { result, heading: createRef<HTMLHeadingElement>() })
  );
  expect(cells(html, "Total")).toEqual(["20", "Unknown"]);
  expect(cells(html, "Measured")).toEqual(["20", "Unknown"]);
  expect(cells(html, "Missing")).toEqual(["0", "Unknown"]);
});
