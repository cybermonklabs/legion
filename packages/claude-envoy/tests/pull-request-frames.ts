export const HEAD = "1111111111111111111111111111111111111111"
export const NEXT_HEAD = "2222222222222222222222222222222222222222"

const RUNS = {
  failed: [
    { name: "lint", group: "passed" },
    { name: "test", group: "failed" },
  ],
  passed: [
    { name: "lint", group: "passed" },
    { name: "test", group: "passed" },
  ],
} as const

export function topicOf(raw: string): string {
  const parsed: unknown = JSON.parse(raw)
  if (typeof parsed !== "object" || parsed === null || !("topic" in parsed)) return ""
  return typeof parsed.topic === "string" ? parsed.topic : ""
}

export interface PullRequestFrames {
  readonly name: string
  readonly topic: string
  readonly checks: string
  readonly follow: string
  readonly ended: string
  event(action: string, head?: string, extra?: Readonly<Record<string, unknown>>): string
  settlement(
    head: string,
    result: keyof typeof RUNS,
    options?: { readonly replaces?: boolean },
  ): string
}

let pullRequests = 0
let events = 0

function frame(topic: string, summary: string, payload: object): string {
  events += 1
  const id = `github-${events}`
  return JSON.stringify({
    event_id: id,
    source: "github",
    source_event_id: `delivery-${id}`,
    topic,
    dedupe_key: `github.${id}`,
    issued_at: Date.now() + events,
    payload_summary: summary,
    payload: JSON.stringify(payload),
  })
}

export function pullRequestFrames(): PullRequestFrames {
  pullRequests += 1
  const number = String(7000 + pullRequests)
  const name = `acme/widgets#${number}`
  const topic = `notifications.github.acme.widgets.pr.${number}`
  const checks = `${topic}.checks`
  return {
    name,
    topic,
    checks,
    follow: `${topic}.>`,
    ended: `This session will end its follows of pull request ${name}.`,
    event: (action, head = HEAD, extra = {}) =>
      frame(topic, `${name} ${action}`, {
        kind: "pr",
        action,
        repo: "acme/widgets",
        number,
        head_sha: head,
        updated_at: new Date(Date.now() + events).toISOString(),
        ...extra,
      }),
    settlement(head, result, { replaces = false } = {}) {
      const runs = RUNS[result]
      const failing = runs.filter(({ group }) => group === "failed")
      const passed = runs.filter(({ group }) => group === "passed")
      return frame(checks, `${name} checks ${result}`, {
        kind: "checks",
        repo: "acme/widgets",
        number,
        sha: head,
        check_runs: runs.map(({ name: run }, index) => ({ name: run, id: index + 1 })),
        failing_checks: failing.map(({ name: run }) => ({
          name: run,
          url: `https://example.invalid/runs/${run}`,
        })),
        check_run_details: runs.map(({ name: run, group }, index) => ({
          name: run,
          id: index + 1,
          status: "completed",
          group,
          disposition: "current",
        })),
        run_counts: { passed: passed.length, failed: failing.length },
        ...(replaces ? { superseded_settlement: "true" } : {}),
      })
    },
  }
}
