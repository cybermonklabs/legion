export function lazyDateTimeFormat(
  locale: string,
  options: Intl.DateTimeFormatOptions & { timeZone: string }
): Pick<Intl.DateTimeFormat, "format"> {
  const fixed = { ...options };
  let made: Intl.DateTimeFormat | undefined;
  return {
    format: (date) => {
      made ??= new Intl.DateTimeFormat(locale, fixed);
      return made.format(date);
    },
  };
}
