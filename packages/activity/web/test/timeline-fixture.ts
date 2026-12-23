const issue = "TEST-1";
const role = "architect";
const host = "fixture-host";
const sessionId = "fixture-session-00a1b2";
const generation = "fixture-generation";
const buckets = [0, 1, 2, 1, 0, 1, 1, 0];
const work = { model: 3_600_000, stalled: 120_000 };

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: Number(process.argv[2]),
  fetch(request) {
    const { pathname, searchParams: params } = new URL(request.url);
    const from = params.get("from");
    const to = params.get("to");
    if (!from || !to) return invalid("Supply the selected window.");
    const root = params.get("root");
    const large = root === "TEST-500";
    if (root !== issue && root !== "TEST-999" && !large) return invalid("Supply a fixture root.");
    if (root === issue && params.getAll("related").join() !== "TEST-2")
      return invalid("Supply the related root.");
    const receipt = {
      scope: { kind: "roots", roots: root === issue ? [issue, "TEST-2"] : [root] },
      window: { from, to },
      label: root === issue ? "TEST-1 + TEST-2" : root,
      generation,
      publishedAt: "2026-01-02T03:04:00.000Z",
      coverage: [
        {
          source: "intervals",
          host,
          through: "2026-01-02T03:00:00.000Z",
          state: "partial",
          detail: "The host is not current.",
        },
      ],
      refreshError: "Fixture refresh failed.",
    };
    if (large && pathname === "/api/timeline") {
      const cursor = params.get("cursor");
      if (cursor !== null && (cursor !== "next-issue" || params.get("generation") !== generation)) {
        return invalid("Use the cursor and generation from the first issue page.");
      }
      const rows = Array.from({ length: cursor ? 1 : 50 }, (_, i) => ({
        key: `TEST-${cursor ? 551 : 501 + i}`,
        title: null,
        status: "todo",
        sessions: 1,
        buckets,
        work,
        marks: [],
      }));
      return Response.json({
        receipt,
        totals: { issues: 51, sessions: 51, work },
        bucketMs: Math.ceil((Date.parse(to) - Date.parse(from)) / buckets.length),
        density: buckets,
        issues: { rows, next: cursor ? null : "next-issue" },
      });
    }
    if (pathname === "/api/timeline")
      return Response.json({
        receipt,
        totals: {
          issues: root === issue ? 1 : 0,
          sessions: root === issue ? 2 : 0,
          work: root === issue ? work : null,
        },
        bucketMs: Math.ceil((Date.parse(to) - Date.parse(from)) / buckets.length),
        density: root === issue ? buckets : buckets.map(() => 0),
        issues: {
          rows:
            root !== issue
              ? []
              : [
                  {
                    key: issue,
                    title: "Measure browser activity",
                    status: "in_progress",
                    sessions: 2,
                    buckets,
                    work,
                    marks: [{ bucket: 2, kind: "compaction" }],
                  },
                ],
          next: null,
        },
      });
    if (params.get("generation") !== generation || params.get("issue") !== issue)
      return invalid("Use the issue's generation.");
    if (pathname === "/api/timeline/roles")
      return Response.json({ receipt, roles: [{ role, sessions: 2, buckets, work }] });
    if (pathname === "/api/timeline/sessions" && params.get("role") === role)
      return Response.json({
        receipt,
        sessions: {
          rows: [
            {
              host,
              sessionId,
              title: "Review browser evidence",
              startedAt: from,
              endedAt: null,
              evidence: ["title"],
              buckets,
              work,
            },
          ],
          next: null,
        },
      });
    if (pathname === "/api/timeline/markers") {
      if (
        params.has("host") &&
        (params.get("host") !== host || params.get("session") !== sessionId)
      )
        return invalid("Use the full session identity.");
      return Response.json({
        receipt,
        markers: {
          rows: [
            { id: "m1", kind: "compaction", at: from, label: "Fixture compaction", href: null },
          ],
          next: null,
        },
      });
    }
    if (
      pathname === "/api/timeline/transcript" &&
      params.get("host") === host &&
      params.get("session") === sessionId
    )
      return Response.json({
        receipt,
        entries: {
          rows: [
            { id: "t1", kind: "assistant", at: from, text: "A transcript entry from the fixture." },
          ],
          next: null,
        },
      });
    return invalid("Unknown fixture request.");
  },
});
console.log(`Fixture API at ${server.url}`);

function invalid(message: string) {
  return Response.json({ error: { code: "fixture_request", message } }, { status: 400 });
}
