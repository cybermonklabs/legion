import { expect, spyOn, test } from "bun:test";
import type { IssueReferenceSummary } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";
import { api } from "../../api/client";
import { artifactVersionUrl } from "../artifacts/version-address";
import { LinkClickHost, useLinkOpener } from "./link-open";

function wrapper(client: QueryClient) {
  return function Wrapper({ children }: { children: ReactNode }) {
    return (
      <QueryClientProvider client={client}>
        <MemoryRouter>{children}</MemoryRouter>
      </QueryClientProvider>
    );
  };
}

const summary: IssueReferenceSummary = {
  documents: [
    {
      id: "a-1",
      kind: "markdown",
      latest_version: 3,
      name: "design.md",
      primary: true,
      slug: "design",
    },
  ],
  key: "CORE-1",
  project: "CORE",
  status: "todo",
  title: "Ship the release",
};

const PINNED = "dispatch://CORE-1/spec#b-x@v2";
const PINNED_PATH = "/issues/CORE-1/artifacts/design?v=2";
const BLOCK_PATH = `${PINNED_PATH}#b-x`;
const OLD_DOWNLOAD = "/api/v1/issues/CORE-1/artifacts/design/versions/2?download=true";

function observeReservedTab() {
  const location = {
    href: "about:blank",
    replace: (href: string) => {
      location.href = href;
    },
  };
  const tab = {
    closed: false,
    close: () => {
      tab.closed = true;
    },
    location,
    opener: window,
  };
  const open = spyOn(window, "open").mockReturnValue(tab as unknown as Window);
  return { open, tab };
}

test("an independent pinned tab loses its opener and finishes after its source goes away", async () => {
  const response = Promise.withResolvers<IssueReferenceSummary>();
  const read = spyOn(api, "getIssueSummary").mockReturnValue(response.promise);
  const { open, tab } = observeReservedTab();
  const view = renderHook(useLinkOpener, { wrapper: wrapper(new QueryClient()) });
  try {
    act(() => view.result.current(PINNED, { newTab: true }));
    expect(open).toHaveBeenCalledTimes(1);
    expect(tab.opener).toBeNull();
    expect(tab.location.href).toBe("about:blank");
    view.unmount();
    response.resolve(summary);
    await waitFor(() => expect(tab.location.href).toBe(`${window.location.origin}${BLOCK_PATH}`));
    expect(tab.closed).toBe(false);
  } finally {
    response.resolve(summary);
    view.unmount();
    open.mockRestore();
    read.mockRestore();
  }
});

function openerPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  function Source() {
    const open = useLinkOpener();
    return (
      <>
        <button type="button" onClick={() => open(PINNED, { newTab: false })}>
          Slow pinned
        </button>
        <button type="button" onClick={() => open(PINNED, { newTab: true })}>
          Independent tab
        </button>
        <button type="button" onClick={() => open(OLD_DOWNLOAD, { newTab: false })}>
          Slow download
        </button>
      </>
    );
  }
  function Page() {
    const open = useLinkOpener();
    const navigate = useNavigate();
    const location = useLocation();
    const [showsSource, setShowsSource] = useState(true);
    return (
      <>
        {showsSource && <Source />}
        <button type="button" onClick={() => open("dispatch://CORE-2", { newTab: false })}>
          Immediate link
        </button>
        <button
          type="button"
          onClick={() => open("dispatch://CORE-2/spec#b-x@v2", { newTab: false })}
        >
          Newer pinned
        </button>
        <button type="button" onClick={() => navigate("/settings")}>
          Page navigation
        </button>
        <button type="button" onClick={() => setShowsSource(false)}>
          Unmount source
        </button>
        <output data-testid="location">{`${location.pathname}${location.search}${location.hash}`}</output>
      </>
    );
  }
  return { client, user: userEvent.setup(), view: render(<Page />, { wrapper: wrapper(client) }) };
}

async function finishRead(client: QueryClient, key: string, answer: () => void): Promise<void> {
  await act(async () => {
    answer();
  });
  await waitFor(() =>
    expect(client.getQueryState(["issue-summary", key])?.fetchStatus).toBe("idle")
  );
  await act(async () => {});
}

for (const [next, destination] of [
  ["Immediate link", "/issues/CORE-2"],
  ["Page navigation", "/settings"],
  ["Unmount source", "/"],
] as const) {
  test(`a late same-tab answer cannot navigate after ${next}`, async () => {
    const response = Promise.withResolvers<IssueReferenceSummary>();
    const read = spyOn(api, "getIssueSummary").mockReturnValue(response.promise);
    const { client, user, view } = openerPage();
    try {
      await user.click(view.getByRole("button", { name: "Slow pinned" }));
      expect(read).toHaveBeenCalledTimes(1);
      await user.click(view.getByRole("button", { name: next }));
      expect(view.getByTestId("location").textContent).toBe(destination);
      await finishRead(client, "CORE-1", () => response.resolve(summary));
      expect(view.getByTestId("location").textContent).toBe(destination);
    } finally {
      response.resolve(summary);
      view.unmount();
      read.mockRestore();
    }
  });
}

for (const [older, readable] of [
  ["Slow pinned", true],
  ["Slow download", false],
] as const) {
  test(`a newer same-tab link supersedes an unresolved ${older} before either read finishes`, async () => {
    const first = Promise.withResolvers<IssueReferenceSummary>();
    const second = Promise.withResolvers<IssueReferenceSummary>();
    const read = spyOn(api, "getIssueSummary").mockImplementation((key) =>
      key === "CORE-1" ? first.promise : second.promise
    );
    const { client, user, view } = openerPage();
    try {
      await user.click(view.getByRole("button", { name: older }));
      await user.click(view.getByRole("button", { name: "Newer pinned" }));
      expect(read).toHaveBeenCalledTimes(2);
      await finishRead(client, "CORE-1", () =>
        readable ? first.resolve(summary) : first.reject(new Error("not allowed"))
      );
      expect(view.getByTestId("location").textContent).toBe("/");
      await finishRead(client, "CORE-2", () => second.resolve({ ...summary, key: "CORE-2" }));
      expect(view.getByTestId("location").textContent).toBe(
        "/issues/CORE-2/artifacts/design?v=2#b-x"
      );
    } finally {
      first.resolve(summary);
      second.resolve(summary);
      view.unmount();
      read.mockRestore();
    }
  });
}

test("a failed same-tab pin lookup leaves the reader where they are", async () => {
  const response = Promise.withResolvers<IssueReferenceSummary>();
  const read = spyOn(api, "getIssueSummary").mockReturnValue(response.promise);
  const { client, user, view } = openerPage();
  try {
    await user.click(view.getByRole("button", { name: "Slow pinned" }));
    expect(read).toHaveBeenCalledTimes(1);
    await finishRead(client, "CORE-1", () => response.reject(new Error("slug read failed")));
    expect(view.getByTestId("location").textContent).toBe("/");
  } finally {
    response.resolve(summary);
    view.unmount();
    read.mockRestore();
  }
});

for (const [tabLocation, closes] of [
  ["about:blank", true],
  ["https://example.test/reader", false],
] as const) {
  test(`a failed pinned lookup only closes the tab while it is still blank (${tabLocation})`, async () => {
    const response = Promise.withResolvers<IssueReferenceSummary>();
    const read = spyOn(api, "getIssueSummary").mockReturnValue(response.promise);
    const { open, tab } = observeReservedTab();
    const { client, user, view } = openerPage();
    try {
      await user.click(view.getByRole("button", { name: "Independent tab" }));
      expect(open).toHaveBeenCalledTimes(1);
      expect(tab.opener).toBeNull();
      tab.location.href = tabLocation;
      await finishRead(client, "CORE-1", () => response.reject(new Error("slug read failed")));
      expect(tab.closed).toBe(closes);
      expect(tab.location.href).toBe(tabLocation);
      expect(view.getByTestId("location").textContent).toBe("/");
    } finally {
      response.resolve(summary);
      view.unmount();
      open.mockRestore();
      read.mockRestore();
    }
  });
}

function oldDownloadPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  function Place() {
    const location = useLocation();
    return <output data-testid="location">{`${location.pathname}${location.search}`}</output>;
  }
  const view = render(
    <>
      <LinkClickHost />
      <div className="dispatch-markdown">
        <a href={PINNED_PATH} data-dispatch-href={OLD_DOWNLOAD}>
          The file
        </a>
      </div>
      <Place />
    </>,
    { wrapper: wrapper(client) }
  );
  return { client, user: userEvent.setup(), view };
}

test("a plain click on an old download address reads the file's id and downloads that version", async () => {
  const read = spyOn(api, "getIssueSummary").mockResolvedValue(summary);
  const assign = spyOn(window.location, "assign").mockImplementation(() => undefined);
  const { open } = observeReservedTab();
  const { user, view } = oldDownloadPage();
  try {
    expect(read).not.toHaveBeenCalled();
    await user.click(view.getByRole("link", { name: "The file" }));
    await waitFor(() =>
      expect(assign.mock.calls).toEqual([[artifactVersionUrl("a-1", 2, { download: true })]])
    );
    expect(read.mock.calls).toEqual([["CORE-1"]]);
    expect(open).not.toHaveBeenCalled();
    expect(view.getByTestId("location").textContent).toBe("/");
  } finally {
    view.unmount();
    open.mockRestore();
    assign.mockRestore();
    read.mockRestore();
  }
});

test("a download asked for while another's file is still being read leaves both to download", async () => {
  const response = Promise.withResolvers<IssueReferenceSummary>();
  const read = spyOn(api, "getIssueSummary").mockReturnValue(response.promise);
  const assign = spyOn(window.location, "assign").mockImplementation(() => undefined);
  const view = renderHook(useLinkOpener, { wrapper: wrapper(new QueryClient()) });
  try {
    act(() => view.result.current(OLD_DOWNLOAD, { newTab: false }));
    act(() => view.result.current(OLD_DOWNLOAD.replace("/2?", "/1?"), { newTab: false }));
    response.resolve(summary);
    await waitFor(() =>
      expect(assign.mock.calls).toEqual([
        [artifactVersionUrl("a-1", 2, { download: true })],
        [artifactVersionUrl("a-1", 1, { download: true })],
      ])
    );
  } finally {
    response.resolve(summary);
    view.unmount();
    assign.mockRestore();
    read.mockRestore();
  }
});

for (const [outcome, readable] of [
  ["downloads the file and closes the tab", true],
  ["opens the file's page in the tab where the file cannot be read", false],
] as const) {
  test(`a Ctrl click on an old download address reserves its tab at once and ${outcome}`, async () => {
    const response = Promise.withResolvers<IssueReferenceSummary>();
    const read = spyOn(api, "getIssueSummary").mockReturnValue(response.promise);
    const assign = spyOn(window.location, "assign").mockImplementation(() => undefined);
    const { open, tab } = observeReservedTab();
    const { client, user, view } = oldDownloadPage();
    try {
      await user.keyboard("{Control>}");
      await user.click(view.getByRole("link", { name: "The file" }));
      expect(open.mock.calls).toEqual([["about:blank", "_blank"]]);
      await finishRead(client, "CORE-1", () =>
        readable ? response.resolve(summary) : response.reject(new Error("not allowed"))
      );
      expect(assign.mock.calls).toEqual(
        readable ? [[artifactVersionUrl("a-1", 2, { download: true })]] : []
      );
      expect(tab.closed).toBe(readable);
      expect(tab.location.href).toBe(
        readable ? "about:blank" : `${window.location.origin}${PINNED_PATH}`
      );
      expect(open).toHaveBeenCalledTimes(1);
      expect(view.getByTestId("location").textContent).toBe("/");
    } finally {
      response.resolve(summary);
      view.unmount();
      open.mockRestore();
      assign.mockRestore();
      read.mockRestore();
    }
  });
}

test("an old download address whose file cannot be read opens the file's page", async () => {
  const read = spyOn(api, "getIssueSummary").mockRejectedValue(new Error("not allowed"));
  const assign = spyOn(window.location, "assign").mockImplementation(() => undefined);
  const { user, view } = oldDownloadPage();
  try {
    await user.click(view.getByRole("link", { name: "The file" }));
    await waitFor(() => expect(view.getByTestId("location").textContent).toBe(PINNED_PATH));
    expect(read).toHaveBeenCalledTimes(1);
    expect(assign).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    assign.mockRestore();
    read.mockRestore();
  }
});

test("the editor's opener takes an old address of a file by its slug to the file's page", () => {
  const assign = spyOn(window.location, "assign").mockImplementation(() => undefined);
  const view = renderHook(() => ({ location: useLocation(), open: useLinkOpener() }), {
    wrapper: wrapper(new QueryClient()),
  });
  try {
    act(() =>
      view.result.current.open("/api/v1/issues/CORE-1/artifacts/design/versions/2", {
        newTab: false,
      })
    );
    const { pathname, search } = view.result.current.location;
    expect(`${pathname}${search}`).toBe(PINNED_PATH);
    expect(assign).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    assign.mockRestore();
  }
});

for (const [label, destination] of [
  ["Plan", "/issues/CORE-1/plan"],
  ["Conversation", "/issues/CORE-1/conversation"],
] as const) {
  test(`a rendered ${label} link navigates to its validated destination`, async () => {
    function Location() {
      return <output data-testid="location">{useLocation().pathname}</output>;
    }
    const view = render(
      <>
        <LinkClickHost />
        <div className="dispatch-markdown">
          <a href={destination} data-dispatch-ref="dispatch://CORE-1">
            {label}
          </a>
        </div>
        <Location />
      </>,
      { wrapper: wrapper(new QueryClient()) }
    );
    try {
      const link = view.getByRole("link", { name: label });
      const modified = new MouseEvent("click", { bubbles: true, cancelable: true, ctrlKey: true });
      act(() => {
        link.dispatchEvent(modified);
      });
      expect(modified.defaultPrevented).toBe(false);
      expect(link.getAttribute("href")).toBe(destination);
      expect(view.getByTestId("location").textContent).toBe("/");
      await userEvent.setup().click(link);
      expect(view.getByTestId("location").textContent).toBe(destination);
    } finally {
      view.unmount();
    }
  });
}

test("a rendered blank link refuses Ctrl, Cmd and middle clicks, and a usable link keeps native gestures", () => {
  const view = render(
    <>
      <LinkClickHost />
      <div className="dispatch-markdown" />
    </>,
    { wrapper: wrapper(new QueryClient()) }
  );
  try {
    const body = view.container.querySelector(".dispatch-markdown");
    if (body === null) throw new Error("missing Markdown body");
    for (const [href, prevented] of [
      ["", true],
      ["  ", true],
      ["https://example.test/", false],
    ] as const) {
      const link = document.createElement("a");
      link.setAttribute("href", href);
      body.append(link);
      for (const [type, gesture] of [
        ["click", { ctrlKey: true }],
        ["click", { metaKey: true }],
        ["auxclick", { button: 1 }],
      ] as const) {
        const event = new MouseEvent(type, { ...gesture, bubbles: true, cancelable: true });
        act(() => {
          link.dispatchEvent(event);
        });
        expect(
          event.defaultPrevented,
          `${type} ${JSON.stringify(gesture)} on ${JSON.stringify(href)}`
        ).toBe(prevented);
      }
    }
  } finally {
    view.unmount();
  }
});
