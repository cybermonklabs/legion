import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { reloadKeepingWrites } from "../../__tests__/kept-sends-harness";
import { signedInClient } from "../../__tests__/reloaded-write";
import { newSendKey } from "../../lib/send-key";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import "./priority-writes";

interface Taken {
  readonly body: unknown;
  readonly route: string;
}

interface EarlierWrite {
  readonly body: Record<string, unknown>;
  readonly detail: unknown;
  readonly kind: string;
  readonly label: string;
  readonly method: "PATCH" | "POST";
  readonly name: string;
  readonly path: string;
  readonly text: string;
}

const EARLIER_WRITES: EarlierWrite[] = [
  {
    body: { expected: { title: "One" }, title: "Mine" },
    detail: { attribute: "title", expected: "One", id: "p1", text: "Mine" },
    kind: "priority-text",
    label: "Rename the priority “One” to “Mine”",
    method: "PATCH",
    name: "a priority's title",
    path: "/priorities/p1",
    text: "Mine",
  },
  {
    body: { description: "Why it matters.", expected: { description: "" } },
    detail: { attribute: "description", expected: "", id: "p1", text: "Why it matters." },
    kind: "priority-text",
    label: "Description of the priority “One”",
    method: "PATCH",
    name: "a priority's description",
    path: "/priorities/p1",
    text: "Why it matters.",
  },
  {
    body: { title: "Mine" },
    detail: "Mine",
    kind: "priority-new",
    label: "New priority “Mine”",
    method: "POST",
    name: "a new priority",
    path: "/priorities",
    text: "Mine",
  },
];

let server = new Map<string, Taken>();
let asked: string[] = [];
let network: Mock<typeof fetch>;

function take(key: string, method: string, path: string, body: unknown): Response {
  const route = `${method} ${path}`;
  const first = server.get(key);
  const headers = { "Idempotency-Key": key };
  if (first !== undefined && first.route !== route) {
    return Response.json(
      { code: "KEY_REUSED", error: "the key was used for another request" },
      { headers, status: 422 }
    );
  }
  server.set(key, { body, route });
  return Response.json({ id: "p1" }, { headers, status: method === "POST" ? 201 : 200 });
}

beforeEach(() => {
  server = new Map();
  asked = [];
  const real = globalThis.fetch;
  network = spyOn(globalThis, "fetch").mockImplementation((async (input, init) => {
    const key = new Headers(init?.headers).get("Idempotency-Key");
    if (key === null) return real(input, init);
    asked.push(key);
    return take(key, init?.method ?? "", String(input), JSON.parse(String(init?.body)));
  }) as typeof fetch);
});

afterEach(() => {
  network.mockRestore();
});

function keepFromTheEarlierPage({ body, detail, kind, label, method, path }: EarlierWrite): string {
  const key = newSendKey();
  const kept = {
    carried: method,
    detail,
    key,
    keyed: true,
    kind,
    label,
    login: "alice",
    made: "saved",
    presentation: "indicator",
    pressedAt: Date.now(),
    request: { body, method, path: `/api/v1${path}` },
    sent: true,
    state: { status: "sending" },
    target: null,
    version: 1,
  };
  window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(kept));
  return key;
}

function reloaded() {
  const client = signedInClient();
  const view = render(
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  act(() => writesOf(client).resume("alice"));
  return { close: view.unmount, writes: writesOf(client) };
}

test.each(EARLIER_WRITES)(
  "$name saved at the address that ends goes to the new one under its key after a reload, where the first attempt never arrived",
  async (write) => {
    const key = keepFromTheEarlierPage(write);
    const { close, writes } = reloaded();
    try {
      await waitFor(() => expect(writes.rows()).toEqual([]));
      expect(asked).toEqual([key]);
      expect(server.get(key)).toEqual({
        body: write.body,
        route: `${write.method} /api/v2${write.path}`,
      });
      expect(window.sessionStorage.getItem(`dispatch.write:${key}`)).toBeNull();
    } finally {
      close();
    }
  }
);

test.each(EARLIER_WRITES)(
  "$name saved at the address that ends is stored once where the first attempt landed: the page shows its text and offers no second send, also after another reload",
  async (write) => {
    const key = keepFromTheEarlierPage(write);
    take(key, write.method, `/api/v1${write.path}`, write.body);
    let page = reloaded();
    const askedToLook = () => {
      expect(
        screen.getByText(
          `Not confirmed: ${write.label} — it may have been saved. Dispatch answered an earlier try, so look there before you write it again.`
        )
      ).toBeVisible();
      expect(screen.getByLabelText("Your text:")).toHaveTextContent(write.text);
      expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    };
    try {
      await waitFor(askedToLook);
      reloadKeepingWrites(page.close);
      page = reloaded();
      askedToLook();

      const [row] = page.writes.rows();
      act(() => page.writes.retry(row?.id ?? 0));
      askedToLook();
      expect(asked).toEqual([key]);
      expect([...server]).toEqual([
        [key, { body: write.body, route: `${write.method} /api/v1${write.path}` }],
      ]);

      await userEvent.click(screen.getByRole("button", { name: "Discard" }));
      expect(page.writes.rows()).toEqual([]);
      expect(window.sessionStorage.getItem(`dispatch.write:${key}`)).toBeNull();
    } finally {
      page.close();
    }
  }
);

test("a conflict that the earlier page kept stays a conflict after a reload, and sends nothing", () => {
  const [title] = EARLIER_WRITES;
  if (title === undefined) throw new Error("no title write");
  const key = keepFromTheEarlierPage(title);
  const entry = `dispatch.write:${key}`;
  const kept = JSON.parse(window.sessionStorage.getItem(entry) ?? "");
  kept.state = {
    refusal: {
      code: "PRIORITY_CHANGED",
      kind: "api",
      message: "Another person changed this text while you wrote.",
      status: 409,
    },
    status: "refused",
  };
  window.sessionStorage.setItem(entry, JSON.stringify(kept));
  const { close, writes } = reloaded();
  try {
    expect(writes.rows()).toMatchObject([{ key, status: "refused", unseen: undefined }]);
    expect(screen.queryByText(/may have been saved/)).toBeNull();
    expect(asked).toEqual([]);
  } finally {
    close();
  }
});
