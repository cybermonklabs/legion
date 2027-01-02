import { afterEach, beforeEach, expect, test } from "bun:test";
import type { Window as HappyDOMWindow } from "happy-dom";

import { setDispatchOrigins } from "../../api/origins";
import { artifactVersionUrl } from "../artifacts/version-address";
import { fileAtVersion } from "./file-address";

const ID = "3f0c6f3e-6f0a-4f43-9d7c-0d5c6f1c2b7a";
const HERE = "https://dispatch.test";
const ALSO_HERE = "https://dispatch.example.test";
const testWindow = window as unknown as HappyDOMWindow;
let pageBefore = "about:blank";

beforeEach(() => {
  pageBefore = window.location.href;
  testWindow.happyDOM.setURL(`${HERE}/issues/CORE-1/conversation`);
  setDispatchOrigins([ALSO_HERE]);
});

afterEach(() => {
  setDispatchOrigins([]);
  testWindow.happyDOM.setURL(pageBefore);
});

const BY_SLUG = [
  [
    "an issue's file",
    "/api/v1/issues/CORE-1/artifacts/shot-png/versions/2",
    "/issues/CORE-1/artifacts/shot-png?v=2",
    "dispatch://CORE-1/artifact/shot-png@v2",
  ],
  [
    "a project's file",
    "/api/v1/projects/CORE/artifacts/plan-png/versions/3",
    "/projects/CORE/documents/plan-png?version=3",
    "dispatch://CORE/artifact/plan-png@v3",
  ],
  [
    "a conversation's file",
    "/api/v1/agents/ses-1/artifacts/face-png/versions/1",
    "/agents/ses-1/artifacts/face-png?v=1",
    "dispatch://agent/ses-1/artifact/face-png@v1",
  ],
] as const;

for (const host of ["", HERE, ALSO_HERE]) {
  const written = host === "" ? "as a path" : `on ${host}`;

  test.each(["v1", "v2"])(
    `a file by its id under /api/%s, ${written}, is the file at its version`,
    (api) => {
      const address = `${host}/api/${api}/artifacts/${ID}/versions/2`;
      expect(fileAtVersion(address)).toEqual({
        link: artifactVersionUrl(ID, 2),
        picture: artifactVersionUrl(ID, 2),
      });
      const download = artifactVersionUrl(ID, 2, { download: true });
      expect(fileAtVersion(`${address}?download=true`)).toEqual({
        link: download,
        picture: download,
      });
    }
  );

  test.each(BY_SLUG)(
    `%s by its slug, ${written}, is its page as a link and its reference as a picture`,
    (_, path, link, picture) => {
      expect(fileAtVersion(`${host}${path}`)).toEqual({ link, picture });
    }
  );
}

test.each([`/api/v1/artifacts/${ID}/versions/2`, ...BY_SLUG.map(([, path]) => path)])(
  "%s with zeros before its version's number is the same file",
  (path) => {
    const padded = path.replace(/\/(\d+)$/u, "/00$1");
    expect(padded).not.toBe(path);
    expect(fileAtVersion(padded)).toEqual(fileAtVersion(path));
  }
);

test.each(BY_SLUG)(
  "%s by its slug with download=true names the file that a click downloads",
  (_, path, link, picture) => {
    const file = fileAtVersion(`${path}?download=true`);
    expect(file).toMatchObject({ link, picture });
    expect(file?.downloads?.version).toBe(Number(path.slice(path.lastIndexOf("/") + 1)));
  }
);

test("the keys that choose another answer of the route are left out, and a fragment stays on a link", () => {
  expect(
    fileAtVersion(
      `/api/v1/artifacts/${ID}/versions/2?as_of=2026-12-01T00:00:00Z&blocks=true#page=3`
    )?.link
  ).toBe(`${artifactVersionUrl(ID, 2)}#page=3`);
  expect(
    fileAtVersion("/api/v1/issues/CORE-1/artifacts/plan/versions/2?download=false#top")
  ).toEqual({
    link: "/issues/CORE-1/artifacts/plan?v=2#top",
    picture: "dispatch://CORE-1/artifact/plan@v2",
  });
});

test("a document by its file name is its page as a link, and stays as written as a picture", () => {
  const address = "/api/v1/issues/CORE-1/artifacts/plan.md/versions/2";
  expect(fileAtVersion(address)).toEqual({
    link: "/issues/CORE-1/artifacts/plan.md?v=2",
    picture: address,
  });
});

test.each([
  `https://elsewhere.test/api/v1/artifacts/${ID}/versions/2`,
  `//elsewhere.test/api/v1/artifacts/${ID}/versions/2`,
  "https://elsewhere.test/api/v1/issues/CORE-1/artifacts/shot-png/versions/2",
  `api/v1/artifacts/${ID}/versions/2`,
  `/api/v1/artifacts/${ID}/versions/0`,
  `/api/v1/artifacts/${ID}/versions/2/reviews`,
  `/api/v1/artifacts/${ID}`,
  "/api/v2/issues/CORE-1/artifacts/shot-png/versions/2",
  "/api/v1/issues/core/artifacts/shot-png/versions/2",
  "/issues/CORE-1/artifacts/shot-png?v=2",
  "dispatch://CORE-1/artifact/shot-png@v2",
  "https://[",
  "",
])("%p is no old file address", (address) => {
  expect(fileAtVersion(address)).toBeUndefined();
});
