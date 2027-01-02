// A stand-in for sjawhar/pi-codegraph's src/index.ts in test/issue-pod-check-verdict.test.mjs: it registers a
// `codegraph` tool that posts the query to CODEGRAPH_QUERY_URL with the caller's `git credential fill` token as the
// bearer token (none when git gives none, or for the calls "<ref>/<action>" that the comma-separated FAKE_NO_BEARER
// names, as a tool that lost the caller's credential would; the token under the Basic scheme for the calls that
// FAKE_BASIC_AUTH names), and names the answer's commit in details.hosted.commit, as the real tool does. Plain
// JavaScript, so node runs it as the harness imports it.
import { execFileSync } from "node:child_process";

function credential() {
  try {
    const out = execFileSync("git", ["credential", "fill"], {
      input: "protocol=https\nhost=github.com\n\n",
      encoding: "utf8",
      stdio: ["pipe", "pipe", "ignore"],
    });
    return /^password=(.+)$/m.exec(out)?.[1];
  } catch {
    return undefined;
  }
}

export default function register(pi) {
  pi.registerTool({
    name: "codegraph",
    async execute(_id, params) {
      const headers = { "content-type": "application/json" };
      const call = `${params.ref}/${params.action}`;
      const unsent = (process.env.FAKE_NO_BEARER ?? "").split(",");
      const basic = (process.env.FAKE_BASIC_AUTH ?? "").split(",");
      const token = unsent.includes(call) ? undefined : credential();
      if (token && basic.includes(call))
        headers.authorization = `Basic ${Buffer.from(`x-access-token:${token}`).toString("base64")}`;
      else if (token) headers.authorization = `Bearer ${token}`;
      const res = await fetch(`${process.env.CODEGRAPH_QUERY_URL}/v1/query`, {
        method: "POST",
        headers,
        body: JSON.stringify({
          repo: `github.com/${params.repo}`,
          ref: params.ref,
          argv: [params.action, params.query ?? params.symbol],
        }),
      });
      const body = await res.json().catch(() => null);
      return {
        content: [{ type: "text", text: `${res.status} ${body?.state}` }],
        details: { hosted: { commit: body?.commit ?? null } },
      };
    },
  });
}
