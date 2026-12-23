import { expect, test } from "bun:test";
import { renderToStaticMarkup } from "react-dom/server";
import { recordHref, ViewHeading } from "./view-ui";

test("issue and session links keep the selected issue and transcript identity", () => {
  expect(recordHref({ issue: "VLX-5003" })).toBe("/timeline?root=VLX-5003&related=&focus=VLX-5003");
  expect(recordHref({ session: { issue: "VLX-5003", id: "session-id", host: "box-a" } })).toBe(
    "/timeline?root=VLX-5003&related=&session=session-id&host=box-a"
  );
});

test("pull request links select the exact request and read its recorded history", () => {
  const url = new URL(
    recordHref({ issue: "VLX-5003", pull: { repo: "owner/repo", number: 42 } }),
    "https://example.invalid"
  );
  expect(url.pathname).toBe("/rounds");
  expect(url.searchParams.get("pull")).toBe("owner/repo/42");
  expect(url.searchParams.get("allTime")).toBe("1");
});

test("freshness uses a date and 24-hour UTC time rather than the browser zone", () => {
  const html = renderToStaticMarkup(
    <ViewHeading question="What happened?" readAt="2026-12-23T02:41:00-05:00" />
  );
  expect(html).toContain("Read Dec 23, 07:41 UTC");
  expect(html).toContain("2026-12-23T07:41:00.000Z");
});
