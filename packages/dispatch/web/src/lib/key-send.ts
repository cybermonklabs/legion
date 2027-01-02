export interface KeySend {
  made: boolean;
  readonly refused: () => void;
}

let current: KeySend | undefined;

const NOTHING = (): void => {};

export function startKeySend(
  refused: (send: KeySend) => void,
  ended: (send: KeySend) => void
): KeySend {
  const send: KeySend = { made: false, refused: () => refused(send) };
  current = send;
  setTimeout(() => {
    if (current === send) current = undefined;
    ended(send);
  }, 0);
  return send;
}

export function sendMade(): () => void {
  if (current === undefined) return NOTHING;
  current.made = true;
  return current.refused;
}
