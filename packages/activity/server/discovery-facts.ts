import type { Evidence } from "./discovery-store";

const recordedFormats: readonly [RegExp, string][] = [
  [
    /^Timeline shows (\d+) distinct host\/session pairs in the window\. The shared pull request view returned no link[^.]*\..*$/,
    "$1 sessions in 24 h, no linked pull request.",
  ],
  [
    /^A Dispatch comment reports (\d+) minutes in the runner queue\..*$/,
    "$1 min in the runner queue, per Dispatch comment.",
  ],
  [
    /^The last recorded session ended (\d+) minutes before this read\. Dispatch still shows the issue in progress\..*$/,
    "Last recorded session ended $1 min before the read; issue still in progress.",
  ],
  [
    /^The span was (\d+) minutes\. The median longest (\w+) span on (\d+) sibling issues was (\d+) minutes in the same window\..*$/,
    "Recorded $2 span: $1 min; sibling median: $4 min across $3 issues.",
  ],
  [
    /^Timeline records (\d+) distinct GitHub reviews on this pull request in the last 24 hours\..*$/,
    "$1 GitHub reviews in 24 h.",
  ],
  [
    /^(?:Timeline has an answer and the shared wait view still lists this ask as open|Dispatch has an answer receipt, but the wait view still lists this ask as open)\..*$/,
    "Answer recorded; wait view still lists the ask as open.",
  ],
  [
    /^GitHub recorded (\d+) minutes from job creation to start for (.+?)\. Timeline links the run to this issue\..*$/,
    "$2: $1 min from GitHub job creation to start.",
  ],
  [
    /^(\d+) distinct GitHub (?:reviews|review receipts)(?: recorded)? in 24 hours\..*$/,
    "$1 GitHub reviews in 24 h.",
  ],
  [
    /^(\d+) minutes between the prior attempt’s completion and the next start on the same revision\..*$/,
    "$1 min between attempts on the same revision.",
  ],
  [
    /^The transcript spans (\d+) minutes\. No (?:matching recent stage or claim record|published stage, matching recent Dispatch claim), or issue key in the (?:session )?title, was found\..*$/,
    "$1 min of transcript; no matching issue record found.",
  ],
  [
    /^Estimated \$([\d.]+) in one UTC hour versus \$([\d.]+) in the preceding hour\..*$/,
    "Estimated transcript cost: $$$1 in one UTC hour, up from $$$2.",
  ],
];

export function discoveryFact(
  title: string,
  reason: string,
  evidence: readonly Evidence[]
): string {
  if (reason.startsWith("Model suggestion to inspect:")) {
    const count = new Set(
      evidence.filter(({ label }) => label === "Timeline source").map(({ url }) => url)
    ).size;
    if (count > 0)
      return `${count} linked Timeline ${count === 1 ? "record" : "records"} to compare.`;
  }
  let line = reason.trim().replace(/\s+/g, " ");
  for (const [pattern, fact] of recordedFormats) {
    if (pattern.test(line)) {
      line = line.replace(pattern, fact);
      break;
    }
  }
  const pull = /^([\w.-]+\/[\w.-]+ #\d+):/.exec(title)?.[1];
  if (/^\d+ GitHub reviews in/.test(line) && pull) return `${pull}: ${line}`;
  const number = /^\d+ GitHub reviews in/.test(line) && /pull request (#\d+)/i.exec(title)?.[1];
  if (number) return `Pull request ${number}: ${line}`;
  return line;
}
