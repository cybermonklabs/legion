import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import { Link, MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import { RefPreviewHost } from "./RefPreview";
import { referenceTriggerProps } from "./reference-trigger";
import type { DispatchReferenceRoute } from "./routes";

/** A reference of each kind that names no record (`ReferenceTargetKind`): a component of a
 *  project's architecture, and the three parties - an agent's session, a role and a person. */
const NO_RECORD: readonly (readonly [kind: string, route: DispatchReferenceRoute])[] = [
  ["component", { id: "dispatch-server", kind: "component", project: "CORE" }],
  ["session", { kind: "agent-session", session: "01a1058e-f14f-7684-87eb-3dc885955551" }],
  ["role", { kind: "role", role: "reviewer" }],
  ["person", { kind: "person", login: "alice@example.com" }],
];

// Keyboard focus opens a card for any reference a trigger names, these four kinds among them
// (`parseNodeReference` reads each), and the card draws what `PreviewContent` gives for the
// target's kind: nothing for a target that holds no record.
test("a card for a person, role, session or component reference draws no preview content", () => {
  // The component's architecture read, which the card warms as it opens, never answers here.
  const getArchitecture = spyOn(api, "getArchitecture").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  const view = render(
    <MemoryRouter>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        {NO_RECORD.map(([kind, route]) => (
          <Link key={kind} to="/" {...referenceTriggerProps(route)}>
            {kind}
          </Link>
        ))}
        <RefPreviewHost />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    for (const [kind] of NO_RECORD) {
      const link = screen.getByRole("link", { name: kind });
      act(() => link.focus());
      const card = screen.getByRole("tooltip");
      expect(link, `${kind}: the card is not the link's`).toHaveAttribute(
        "aria-describedby",
        card.id
      );
      expect(card.textContent, `${kind}: the card's content`).toBe("");
      act(() => link.blur());
      expect(screen.queryByRole("tooltip"), `${kind}: the card stays open`).toBeNull();
    }
  } finally {
    view.unmount();
    getArchitecture.mockRestore();
  }
});
