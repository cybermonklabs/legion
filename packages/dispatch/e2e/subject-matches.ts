/** Whether a NATS filter or subscription matches a subject: `*` is one token, a last `>` one or more. */
export function subjectMatches(filter: string, subject: string): boolean {
  const filterTokens = filter.split(".");
  const tokens = subject.split(".");
  for (let index = 0; index < filterTokens.length; index++) {
    const token = filterTokens[index];
    if (token === ">") return tokens.length > index;
    if (index >= tokens.length) return false;
    if (token !== "*" && token !== tokens[index]) return false;
  }
  return filterTokens.length === tokens.length;
}
