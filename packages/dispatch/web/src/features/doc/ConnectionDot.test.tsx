import { expect, test } from "bun:test";
import { render, within } from "@testing-library/react";

import { NoTooltips } from "../issue-page/NoTooltips";
import { ConnectionDot } from "./ConnectionDot";
import type { ConnectionState } from "./connection";

const STATES: readonly { readonly label: string; readonly state: ConnectionState }[] = [
  { label: "connected", state: "connected" },
  { label: "Connecting to the document…", state: "connecting" },
  { label: "The document could not load", state: "failed" },
  { label: "offline", state: "offline" },
];

test("each connection state names itself to a reader", () => {
  for (const { label, state } of STATES) {
    const outside = render(<ConnectionDot connection={state} pending={undefined} />);
    try {
      const status = within(outside.container).getByRole("status", { name: label });
      expect(status).toHaveAttribute("title", label);
      expect(status).not.toHaveAttribute("aria-label");
    } finally {
      outside.unmount();
    }

    const inside = render(
      <NoTooltips>
        <ConnectionDot connection={state} pending={undefined} />
      </NoTooltips>
    );
    try {
      const status = within(inside.container).getByRole("status", { name: label });
      expect(status).toHaveAttribute("aria-label", label);
      expect(status).not.toHaveAttribute("title");
    } finally {
      inside.unmount();
    }
  }
});

test("a pending-edit notice shows its words beside the dot", () => {
  const pending = { count: 2, readOnly: false, rebuiltAt: undefined, stored: true };
  const notice = "2 edits saved in this browser, not confirmed by Dispatch yet.";
  const fullLabel = `offline · ${notice}`;

  const outside = render(<ConnectionDot connection="offline" pending={pending} />);
  try {
    const scope = within(outside.container);
    const status = scope.getByRole("status", { name: fullLabel });
    expect(status).toHaveAttribute("title", fullLabel);
    expect(scope.getByText(notice, { exact: true })).toBeInTheDocument();
  } finally {
    outside.unmount();
  }

  const inside = render(
    <NoTooltips>
      <ConnectionDot connection="offline" pending={pending} />
    </NoTooltips>
  );
  try {
    const scope = within(inside.container);
    const status = scope.getByRole("status", { name: fullLabel });
    expect(status).toHaveAttribute("aria-label", fullLabel);
    expect(status).not.toHaveAttribute("title");
    expect(scope.getByText(notice, { exact: true })).toBeInTheDocument();
  } finally {
    inside.unmount();
  }
});
