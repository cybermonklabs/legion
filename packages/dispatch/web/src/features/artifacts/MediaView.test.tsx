import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import type { Artifact, Version } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { api } from "../../api/client";
import { unplayable } from "./file-words";
import { MediaView } from "./MediaView";

const clip = {
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-clip",
  issue_key: "CORE-1",
  project: "CORE",
  kind: "file",
  name: "clip.webm",
  primary: false,
  ref_key: "CORE-1/clip-webm",
  session_id: null,
  slug: "clip-webm",
  versions: [1, 2].map((number) => ({
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-09T00:00:00Z",
    mime: "video/webm",
    named: false,
    number,
    sha256: `sha-${number}`,
    size: 10,
    summary: null,
  })),
} satisfies Artifact;

let made: string[];
let revoked: string[];
let restore: () => void;

beforeEach(() => {
  made = [];
  revoked = [];
  const create = spyOn(URL, "createObjectURL").mockImplementation(() => {
    const url = `blob:clip-${made.length + 1}`;
    made.push(url);
    return url;
  });
  const revoke = spyOn(URL, "revokeObjectURL").mockImplementation((url: string) => {
    revoked.push(url);
  });
  const read = spyOn(api, "getArtifactVersionBytes").mockImplementation(async (_id, number) => ({
    blob: new Blob([`clip ${number}`], { type: "video/webm" }),
    mime: "video/webm",
    version: number,
  }));
  restore = () => {
    create.mockRestore();
    revoke.mockRestore();
    read.mockRestore();
  };
});

afterEach(() => restore());

function player(version: Version) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const tree = (shown: Version) => (
    <QueryClientProvider client={client}>
      <MediaView artifact={clip} kind="video" version={shown} />
    </QueryClientProvider>
  );
  const view = render(tree(version));
  return { ...view, show: (shown: Version) => view.rerender(tree(shown)) };
}

function video(container: HTMLElement): HTMLVideoElement | null {
  return container.querySelector("video");
}

test("a video plays its version's bytes from an object URL, and the URL is revoked when the player goes", async () => {
  const [first] = clip.versions;
  if (first === undefined) throw new Error("the clip has no version");
  const { container, unmount } = player(first);
  await waitFor(() => expect(video(container)?.getAttribute("src")).toBe("blob:clip-1"));
  expect(made).toEqual(["blob:clip-1"]);
  expect(revoked).toEqual([]);
  unmount();
  expect(revoked).toEqual(["blob:clip-1"]);
});

test("the next version plays from a new object URL and revokes the old one", async () => {
  const [first, second] = clip.versions;
  if (first === undefined || second === undefined) throw new Error("the clip has no two versions");
  const { container, show, unmount } = player(first);
  await waitFor(() => expect(video(container)?.getAttribute("src")).toBe("blob:clip-1"));
  show(second);
  await waitFor(() => expect(video(container)?.getAttribute("src")).toBe("blob:clip-2"));
  expect(revoked).toEqual(["blob:clip-1"]);
  unmount();
  expect(revoked).toEqual(["blob:clip-1", "blob:clip-2"]);
});

test("a video that cannot play says so and revokes its object URL", async () => {
  const [first] = clip.versions;
  if (first === undefined) throw new Error("the clip has no version");
  const { container } = player(first);
  await waitFor(() => expect(video(container)?.getAttribute("src")).toBe("blob:clip-1"));
  act(() => {
    video(container)?.dispatchEvent(new Event("error"));
  });
  expect(screen.getByText(unplayable)).toBeDefined();
  expect(video(container)).toBeNull();
  expect(revoked).toEqual(["blob:clip-1"]);
  expect(made).toEqual(["blob:clip-1"]);
});
