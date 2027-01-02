export function approvedVersions(version: number, carries: number | null | undefined): string {
  return carries == null ? `v${version}` : `v${carries}, carried over to v${version} by Dispatch`;
}
