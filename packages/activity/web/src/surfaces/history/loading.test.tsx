import { expect, spyOn, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { registerDom } from "../../../test/dom";
import { warmingNotice } from "../../api";

const { render, within } = await registerDom("http://activity.test/history?issue=DEMO-1");
// React DOM checks for a document when it loads, so the page loads after the registration.
const { default: surface } = await import("./index");

const progress = "Read 64 of 1130 pull requests of DEMO-1…";

test("while the server reads the tree, the page shows the server's progress words, and the shell's notice does not show them again", async () => {
  const answers = [
    Response.json(
      { error: { code: "warming", message: "Reading the records of DEMO-1…" } },
      { status: 503, headers: { "Retry-After": "1" } }
    ),
    Response.json(
      { error: { code: "warming", message: progress } },
      { status: 503, headers: { "Retry-After": "1" } }
    ),
    Response.json(
      {
        error: {
          code: "read_failed",
          message: "The records of DEMO-1 could not be read: Dispatch refused the read.",
        },
      },
      { status: 502 }
    ),
  ];
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(async () => answers.shift() ?? Response.json({}, { status: 500 }), {
      preconnect: globalThis.fetch.preconnect,
    })
  );
  const view = render(
    <QueryClientProvider client={new QueryClient()}>
      <surface.Component
        selection={null as never}
        setSelection={() => {}}
        onWindowRead={() => {}}
        queryParameters={new URLSearchParams({ issue: "DEMO-1" })}
        setQueryParameters={() => {}}
        ask={() => {}}
      />
    </QueryClientProvider>
  );
  const page = within(view.container);
  try {
    expect(page.getByRole("status").textContent).toBe(
      "Reading the records of DEMO-1 from Dispatch and GitHub…"
    );
    await until(
      "the server's progress words",
      () => page.queryByRole("status")?.textContent === progress
    );
    expect(warmingNotice()).toBeNull();
    await until("the read's failure", () => page.queryByRole("alert") !== null);
    expect(page.getByRole("alert").textContent).toBe(
      "The records of DEMO-1 could not be read: Dispatch refused the read."
    );
    expect(page.queryByRole("status")).toBeNull();
  } finally {
    view.unmount();
    fetch.mockRestore();
  }
});

test("while the server is busy with other reads, the page says so and that it asks again, not that it reads", async () => {
  const answers = [
    Response.json(
      {
        error: {
          code: "busy",
          message:
            "Activity reads at most 2 issue trees at once, and 2 other trees are being read now, so the read of DEMO-1 did not start. Ask again in a few minutes.",
        },
      },
      { status: 503, headers: { "Retry-After": "1" } }
    ),
    Response.json(
      { error: { code: "read_failed", message: "The records of DEMO-1 could not be read." } },
      { status: 502 }
    ),
  ];
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(async () => answers.shift() ?? Response.json({}, { status: 500 }), {
      preconnect: globalThis.fetch.preconnect,
    })
  );
  const view = render(
    <QueryClientProvider client={new QueryClient()}>
      <surface.Component
        selection={null as never}
        setSelection={() => {}}
        onWindowRead={() => {}}
        queryParameters={new URLSearchParams({ issue: "DEMO-1" })}
        setQueryParameters={() => {}}
        ask={() => {}}
      />
    </QueryClientProvider>
  );
  const page = within(view.container);
  try {
    await until(
      "the busy words",
      () =>
        page.queryByRole("status")?.textContent ===
        "The server is busy, so this read has not started. This page asks again in 1 s."
    );
    await until("the read's failure", () => page.queryByRole("alert") !== null);
    expect(page.queryByRole("status")).toBeNull();
  } finally {
    view.unmount();
    fetch.mockRestore();
  }
});

test("the issue box's example key is a made-up one, not a real project's", () => {
  const view = render(
    <QueryClientProvider client={new QueryClient()}>
      <surface.Component
        selection={null as never}
        setSelection={() => {}}
        onWindowRead={() => {}}
        queryParameters={new URLSearchParams()}
        setQueryParameters={() => {}}
        ask={() => {}}
      />
    </QueryClientProvider>
  );
  try {
    expect(
      within(view.container)
        .getByRole("textbox", { name: "Why has this issue taken so long?" })
        .getAttribute("placeholder")
    ).toBe("Issue key, such as DEMO-12");
  } finally {
    view.unmount();
  }
});
