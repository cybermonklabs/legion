import { expect, test } from "bun:test";
import cases from "../fixtures/own-repo-label.json";
import { ownRepoLabel } from "./own-repo-label";

test.each(cases)("ownRepoLabel answers the server's label for $name", ({ labels, links, own }) => {
  const externalLinks = links.map((url) => ({ url }));

  expect(ownRepoLabel(labels, externalLinks) ?? null).toBe(own);
});
