import { expect, test } from "bun:test";
import { preloadReads, preloadScript } from "../server/preload";
import { apiRoutes } from "../shared/page-markers";
import { activityAddress, readAddress } from "../web/src/address";
import { experimentFirstRead } from "../web/src/surfaces/experiment/first-read";
import { timelineFirstRead } from "../web/src/surfaces/timeline/first-read";
import { verifyPageAnswer } from "./page-answer";

const address = new URL(timelineFirstRead.path, "http://activity.test");
const { selection } = readAddress(address.pathname, address.search);
if (!selection) throw new Error("The fixture page has no selection");
const expectedRead = activityAddress(timelineFirstRead.read(selection));
const built = `<!doctype html>
<html lang="en">
  <head>
    <meta charset="UTF-8" />
    <title>Activity</title>
    <script type="module" crossorigin src="/assets/index-a1.js"></script>
    <link rel="stylesheet" crossorigin href="/assets/index-b2.css">
  </head>
  <body>
    <div id="root"></div>
  </body>
</html>
`;
const served = preloadScript(preloadReads(address));

test("the server's answer is the built page with the page's first read started first in the head", async () => {
  const answer = built.replace("<head>", `<head>${served}`);
  expect(await verifyPageAnswer(answer, built, timelineFirstRead, address)).toBe(expectedRead);
});

test.each([
  { name: "a second script", inserted: served + served },
  { name: "a second script element after the first", inserted: `${served}<script></script>` },
  {
    name: "a script that reads another path",
    inserted: preloadScript([activityAddress(experimentFirstRead.read(selection))]),
  },
  {
    name: "a script that starts another read beside the page's",
    inserted: preloadScript([...preloadReads(address), apiRoutes.preview]),
  },
  { name: "no script", inserted: "" },
])("the check refuses an answer with $name", async ({ inserted }) => {
  const answer = built.replace("<head>", `<head>${inserted}`);
  await expect(verifyPageAnswer(answer, built, timelineFirstRead, address)).rejects.toThrow();
});

test.each([
  {
    name: "a changed byte elsewhere",
    answer: built
      .replace("<head>", `<head>${served}`)
      .replace("<title>Activity", "<title>Activitx"),
  },
  { name: "the script after the title", answer: built.replace("</title>", `</title>${served}`) },
])("the check refuses an answer with $name", async ({ answer }) => {
  await expect(verifyPageAnswer(answer, built, timelineFirstRead, address)).rejects.toThrow();
});

test("the check catches a second fetch scheduled by the inserted script", async () => {
  const inserted = served.replace(
    "</script>",
    `;setTimeout(() => fetch(${JSON.stringify(expectedRead)}), 0)</script>`
  );
  const answer = built.replace("<head>", `<head>${inserted}`);
  await expect(verifyPageAnswer(answer, built, timelineFirstRead, address)).rejects.toThrow(
    "must start the page's first read and no other"
  );
});
