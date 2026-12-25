import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import type { Artifact, Version } from "../../api/types";
import { PageFrame } from "./PageFrame";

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

test("the selected file version opens inside an opaque sandbox", () => {
  render(<PageFrame artifact={artifact} version={version} />);
  const frame = screen.getByTitle("dashboard.html");
  expect(frame.getAttribute("sandbox")).toBe("allow-scripts");
  expect(frame.getAttribute("referrerpolicy")).toBe("no-referrer");
  expect(frame.getAttribute("src")).toBe("/api/v2/artifacts/artifact-1/versions/2/page");
  expect(screen.getByText("Loading dashboard.html…")).toBeTruthy();
  fireEvent.load(frame);
  expect(screen.queryByText("Loading dashboard.html…")).toBeNull();
});

test("the full screen button requests fullscreen for the frame's box", () => {
  const { container } = render(<PageFrame artifact={artifact} version={version} />);
  const frame = screen.getByTitle("dashboard.html");
  const box = frame.parentElement;
  if (box === null) throw new Error("frame has no box");
  const requestFullscreen = mock(() => Promise.resolve());
  Object.defineProperty(box, "requestFullscreen", { configurable: true, value: requestFullscreen });
  fireEvent.click(screen.getByRole("button", { name: "Full screen" }));
  expect(container.contains(box)).toBe(true);
  expect(requestFullscreen).toHaveBeenCalledTimes(1);
});
