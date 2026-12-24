const OPENING_FENCE = /^ {0,3}(`{3,}|~{3,})/;

export function fenceOpener(line: string): string | undefined {
  return OPENING_FENCE.exec(line)?.[1];
}

export function closesFence(line: string, opener: string): boolean {
  const fence = OPENING_FENCE.exec(line);
  const run = fence?.[1];
  return (
    fence !== null &&
    run !== undefined &&
    run[0] === opener[0] &&
    run.length >= opener.length &&
    line.slice(fence[0].length).trim() === ""
  );
}
