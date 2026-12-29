export function logRoleClaimWarnings(
  log: (line: string) => void,
  role: string,
  sessionID: string,
  warnings: readonly string[],
): void {
  for (const warning of warnings) {
    log(
      `the Envoy listener warned about the claim of role ${role} for session ${sessionID}: ${warning}`,
    )
  }
}
