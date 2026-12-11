import { expect, test } from "bun:test";

import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { SearchBox } from "@legion/design/components/SearchBox";
import { render, screen } from "@testing-library/react";
import { useState } from "react";

function Host() {
  const [value, setValue] = useState("");
  return (
    <SearchBox
      label="Search issues"
      onChange={setValue}
      placeholder="Key, title or label"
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
