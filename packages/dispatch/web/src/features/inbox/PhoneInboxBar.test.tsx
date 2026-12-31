import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";

import { ControlRow } from "../../components/list/ControlRow";
import { ShellNavigationContext } from "../shell/shell-navigation";
import { PhoneInboxBar } from "./PhoneInboxBar";

function Bar({ narrowed, searching }: { narrowed: number; searching: boolean }): ReactNode {
  return (
    <ControlRow phone={{ label: "Inbox options" }}>
      {(place) =>
        place === "bar" ? (
          <PhoneInboxBar
            narrowingCount={narrowed}
            onCloseSearch={() => undefined}
            onOpenSearch={() => undefined}
            searching={searching}
          />
        ) : null
      }
    </ControlRow>
  );
}

function iconOf(name: string): string | null | undefined {
  return screen.getByRole("button", { name }).querySelector("svg")?.getAttribute("data-icon");
}

const drawer = { hold: () => () => undefined, onOpen: () => undefined, open: false };

test("the phone Inbox bar draws Open navigation, Search, Close search and Options as the shared icon buttons, and Options counts the filters that are on", () => {
  const client = new QueryClient({ defaultOptions: { queries: { enabled: false } } });
  const view = render(<Bar narrowed={1} searching={false} />, {
    wrapper: ({ children }) => (
      <QueryClientProvider client={client}>
        <ShellNavigationContext value={drawer}>{children}</ShellNavigationContext>
      </QueryClientProvider>
    ),
  });
  try {
    expect(iconOf("Open navigation")).toBe("menu");
    const navigation = screen.getByRole("button", { expanded: false, name: "Open navigation" });
    expect(navigation).toHaveAttribute("aria-haspopup", "dialog");
    expect(iconOf("Inbox search")).toBe("search");
    expect(iconOf("Inbox options")).toBe("sliders");
    const options = screen.getByRole("button", { name: "Inbox options" });
    expect(options).toHaveAccessibleDescription("1 active filter");
    expect(within(options).getByText("1")).toHaveAttribute("aria-hidden", "true");

    view.rerender(<Bar narrowed={2} searching />);
    expect(iconOf("Close search")).toBe("close");
    expect(screen.queryByRole("button", { name: "Inbox search" })).toBeNull();
    expect(options).toHaveAccessibleDescription("2 active filters");

    view.rerender(<Bar narrowed={0} searching />);
    expect(options).toHaveAccessibleDescription("");
    expect(options).toHaveTextContent("");
  } finally {
    view.unmount();
  }
});
