export function storedSessionTitle(
  titles: Readonly<Record<string, string>>,
  session: string
): string | undefined {
  const title = titles[session];
  return title === session ? undefined : title;
}
