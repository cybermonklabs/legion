import { beforeAll, expect, spyOn, test } from "bun:test";
import { within } from "@testing-library/react";

import { api } from "../../api/client";
import {
  firstAnswer,
  installAskCardApiMocks,
  openAsk,
  renderCard,
  thread,
} from "../inbox/ask-card-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { DashboardAskBody } from "./DashboardAskBody";

installAskCardApiMocks();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const TAKEN_BACK_AT = "2026-10-08T02:00:00Z";

test("a dashboard ask whose answer was taken back reads its history on a cold load, and says so at the server's time", async () => {
  const ask = openAsk();
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(
    thread(ask, [{ ...firstAnswer, withdrawn_at: TAKEN_BACK_AT }])
  );
  const { view } = renderCard(<DashboardAskBody ask={ask} />);
  try {
    const history = await within(view.container).findByTestId("ask-answer-history");
    const head = history.querySelector("p");
    expect(head?.textContent).toStartWith("Answer taken back");
    expect(head?.querySelector("time")?.getAttribute("datetime")).toBe(TAKEN_BACK_AT);
    expect(history.querySelectorAll("[data-ask-answer-taken-back]")).toHaveLength(1);
    const earlier = history.querySelector("[data-ask-answer-taken-back]");
    expect(earlier?.textContent).toContain("Ship");
    expect(earlier?.querySelector("p div"), "a block inside the earlier pick's paragraph").toBe(
      null
    );
    expect(getAsk.mock.calls.map(([id]) => id)).toContain(ask.id);
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});
