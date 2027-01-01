import { KindGlyph } from "../ui/KindGlyph";
import { initialsOf } from "./initials";
import type { PersonValue } from "./types";

const SIZES = {
  small: "size-5 text-xs leading-5",
  medium: "size-8 text-xs leading-8",
  large: "size-9 text-sm leading-9",
} as const;

export interface PersonAvatarProps {
  readonly value: PersonValue;
  readonly size?: keyof typeof SIZES;
  readonly solid?: boolean;
}

export function personName(value: PersonValue): string | undefined {
  return value.kind === "unknown" ? undefined : value.name?.trim() || undefined;
}

export function PersonAvatar({ value, size = "small", solid = false }: PersonAvatarProps) {
  const agent = value.kind === "agent";
  const name = personName(value);
  const photo = name !== undefined && !agent ? value.avatarUrl : undefined;
  const initials = value.initials ?? (name === undefined ? undefined : initialsOf(name));
  const letters = photo === undefined ? (initials ?? (agent ? undefined : "?")) : undefined;
  const drawing =
    letters === undefined
      ? "grid place-items-center"
      : `block text-center wrap-anywhere ${agent ? "" : "px-px"}`;
  return (
    <span
      aria-hidden="true"
      className={`shrink-0 overflow-hidden font-semibold ${SIZES[size]} ${drawing} ${agent ? "rounded-md" : "rounded-full"} ${solid ? "bg-page-ink text-page-paper" : "bg-surface-muted-strong text-text-muted"}`}
      data-person-avatar=""
    >
      {letters}
      {letters === undefined && photo === undefined && <KindGlyph kind="agent" />}
      {photo !== undefined && <img alt="" className="size-full object-cover" src={photo} />}
    </span>
  );
}
