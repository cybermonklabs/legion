import { createServer } from "node:http";
import { afterAll, beforeAll, expect, mock, test } from "bun:test";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { Artifact, Version } from "../../api/types";
import { PageFrame } from "./PageFrame";

// The iframe loads only from this synthetic loopback server, never from a real Dispatch.
const server = createServer((_request, response) => response.end("<p>synthetic</p>"));
const testWindow = window as unknown as { happyDOM: { setURL(url: string): void } };
const originalURL = window.location.href;

beforeAll(async () => {
  const started = Promise.withResolvers<void>();
  server.once("error", started.reject);
  server.listen(0, "127.0.0.1", started.resolve);
  await started.promise;
  server.off("error", started.reject);
  const address = server.address();
  if (address === null || typeof address === "string") throw new Error("no loopback address");
  testWindow.happyDOM.setURL(`http://127.0.0.1:${address.port}/`);
});

afterAll(async () => {
  testWindow.happyDOM.setURL(originalURL);
  const stopped = Promise.withResolvers<void>();
  server.close((error) => (error === undefined ? stopped.resolve() : stopped.reject(error)));
  await stopped.promise;
});

const version: Version = {
  authors: [{ id: "alice", kind: "user" }],
  created_at: "2026-12-20T00:00:00Z",
  mime: "text/html",
  named: false,
  number: 2,
  size: 20,
  summary: null,
};

const artifact: Artifact = {
  created_at: "2026-12-20T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  kind: "file",
  name: "dashboard.html",
  primary: false,
  project: "CORE",
  ref_key: "CORE-1/dashboard-html",
  session_id: null,
  slug: "dashboard-html",
  versions: [version],
};

test("the selected file version opens inside an opaque sandbox", async () => {
  render(<PageFrame artifact={artifact} version={version} />);
  const frame = screen.getByTitle("dashboard.html");
  expect(frame.getAttribute("sandbox")).toBe("allow-scripts");
  expect(frame.getAttribute("referrerpolicy")).toBe("no-referrer");
  expect(frame.getAttribute("src")).toBe("/api/v2/artifacts/artifact-1/versions/2/page");
  expect(screen.getByText("Loading dashboard.html…")).toBeTruthy();
  await waitFor(() => expect(screen.queryByText("Loading dashboard.html…")).toBeNull());
});

test("the full screen button requests fullscreen for the frame's box", async () => {
  const { container } = render(<PageFrame artifact={artifact} version={version} />);
  const frame = screen.getByTitle("dashboard.html");
  const box = frame.parentElement;
  if (box === null) throw new Error("frame has no box");
  const requestFullscreen = mock(() => Promise.resolve());
  Object.defineProperty(box, "requestFullscreen", { configurable: true, value: requestFullscreen });
  await userEvent.setup().click(screen.getByRole("button", { name: "Full screen" }));
  expect(container.contains(box)).toBe(true);
  expect(requestFullscreen).toHaveBeenCalledTimes(1);
  await waitFor(() => expect(screen.queryByText("Loading dashboard.html…")).toBeNull());
});
