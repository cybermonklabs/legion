const GO_ESCAPED_PATH = /^\/[-a-z0-9._~!$&'()*+,;=:@%[\]/]*$/i;

export function dispatchPathSegments(path: string): readonly string[] | undefined {
  if (!GO_ESCAPED_PATH.test(path)) return undefined;
  try {
    return path.slice(1).split("/").map(decodeURIComponent);
  } catch {
    return undefined;
  }
}

export function matchesDispatchPath(
  segments: readonly string[],
  pattern: readonly (string | null)[]
): boolean {
  return (
    segments.length === pattern.length &&
    segments.every((segment, index) =>
      pattern[index] === null ? segment !== "" && segment !== "/" : segment === pattern[index]
    )
  );
}
