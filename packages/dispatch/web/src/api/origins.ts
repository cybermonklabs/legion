let named: readonly string[] = [];

let answer: { here: string; origins: readonly string[] } | undefined;

export function setDispatchOrigins(origins: readonly string[]): void {
  if (origins.length === named.length && origins.every((origin, at) => origin === named[at])) {
    return;
  }
  named = [...origins];
  answer = undefined;
}

export function dispatchOrigins(): readonly string[] {
  const here = window.location.origin;
  if (answer?.here !== here) {
    answer = { here, origins: [...new Set([here, ...named])] };
  }
  return answer.origins;
}

export function hereHref(href: string): string {
  let url: URL;
  try {
    url = new URL(href);
  } catch {
    return href;
  }
  const here = window.location.origin;
  if (url.origin === here || !dispatchOrigins().includes(url.origin)) {
    return href;
  }
  return `${here}${url.pathname}${url.search}${url.hash}`;
}
