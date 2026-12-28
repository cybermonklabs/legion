import { expect, test } from "bun:test";
import { preloadReads, preloadScript } from "../server/preload";
import { timelineFirstRead } from "../web/src/surfaces/timeline/first-read";
import { verifyPageAnswer } from "./page-answer";

// A built index.html as Vite writes it, and the script the server's preload code writes for the
// reads it starts for /timeline, which the server puts first in the head.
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
const address = new URL("http://activity.test/timeline");
const served = preloadScript(preloadReads(address));

test("the server's answer is the built page with the page's first read started first in the head", () => {
  const answer = built.replace("<head>", `<head>${served}`);
  expect(verifyPageAnswer(answer, built, timelineFirstRead, address)).toStartWith("/api/timeline?");
});

test.each([
  { name: "a second script", inserted: served + served },
  { name: "a second script element after the first", inserted: `${served}<script></script>` },
  {
    name: "a script that reads another path",
    inserted: preloadScript(["/api/experiment/list?hours=24&scope=all"]),
  },
  {
    name: "a script that starts another read beside the page's",
    inserted: preloadScript([...preloadReads(address), "/api/preview"]),
  },
  { name: "no script", inserted: "" },
])("the check refuses an answer with $name", ({ inserted }) => {
  const answer = built.replace("<head>", `<head>${inserted}`);
  expect(() => verifyPageAnswer(answer, built, timelineFirstRead, address)).toThrow();
});

test.each([
  {
    name: "a changed byte elsewhere",
    answer: built
      .replace("<head>", `<head>${served}`)
      .replace("<title>Activity", "<title>Activitx"),
  },
  { name: "the script after the title", answer: built.replace("</title>", `</title>${served}`) },
])("the check refuses an answer with $name", ({ answer }) => {
  expect(() => verifyPageAnswer(answer, built, timelineFirstRead, address)).toThrow();
});
