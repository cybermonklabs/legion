import { expect, test } from "bun:test";

import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { SearchBox } from "@legion/design/components/SearchBox";
import { render, screen } from "@testing-library/react";
import { type KeyboardEvent, type Ref, useState } from "react";

function Host({
  changes,
  onKeyDown,
  ref,
}: {
  changes?: string[];
  onKeyDown?: (event: KeyboardEvent<HTMLInputElement>) => void;
  ref?: Ref<HTMLInputElement>;
}) {
  const [value, setValue] = useState("");
  return (
    <SearchBox
      label="Search issues"
      onChange={(next) => {
        changes?.push(next);
        setValue(next);
      }}
      onKeyDown={onKeyDown}
      placeholder="Key, title or label"
      ref={ref}
      value={value}
    />
  );
}

test("the empty box tells and enforces the server's character cap", () => {
  const view = render(<Host />);
  try {
    const box = screen.getByRole("searchbox", { name: "Search issues" });
    expect(box).toHaveAttribute("maxlength", String(SEARCH_QUERY_MAX));
    expect(box).toHaveAttribute("title", `At most ${SEARCH_QUERY_MAX} characters`);
  } finally {
    view.unmount();
  }
});
