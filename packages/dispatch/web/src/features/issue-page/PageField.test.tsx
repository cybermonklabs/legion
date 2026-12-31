import { expect, test } from "bun:test";
import { Field, Input } from "@legion/design/ui";
import { render, screen } from "@testing-library/react";

import { NoTooltips } from "./NoTooltips";
import { PageField } from "./PageField";

test("on the issue page the page's own field takes the page's palette, and a shared field of another part keeps the app's", () => {
  render(
    <NoTooltips>
      <PageField describedBy="route-help" label="Message route" />
      <Field label="Search">
        <Input />
      </Field>
    </NoTooltips>
  );
  const marked = [...document.querySelectorAll("[data-palette]")];
  expect(marked.length).toBe(1);
  expect(marked[0]).toBe(screen.getByRole("textbox", { name: "Message route" }));
  expect(marked[0]?.getAttribute("data-palette")).toBe("page");
});
