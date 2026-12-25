const directChannel = "e.channel IN ('envoy-agent', 'codex-agent')";
const resolvedPeer = "e.peer_host IS NOT NULL AND e.peer_session IS NOT NULL";
const distinctIssues = "e.source_issue <> e.target_issue";

export const containsGroup = "p.from_at <= e.first_at AND p.to_at > e.last_at";
export const unresolvedPair =
  "(e.peer_host IS NULL OR e.peer_session IS NULL OR e.source_issue IS NULL OR e.target_issue IS NULL)";
export const verifiedPair = `(${resolvedPeer} AND coalesce(${distinctIssues}, 0))`;
export const directPair = `${directChannel} AND ${verifiedPair}`;
export const possiblePair = `${directChannel} AND (${distinctIssues} OR ${unresolvedPair})`;
