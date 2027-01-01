import { KindGlyph } from "../ui/KindGlyph";
import type { PersonValue } from "./types";

const SIZES = {
  small: "size-5 text-xs",
  medium: "size-8 text-xs",
  large: "size-9 text-sm",
} as const;

export interface PersonAvatarProps {
  readonly value: PersonValue;
  readonly size?: keyof typeof SIZES;
  readonly solid?: boolean;
}

export function personName(value: PersonValue): string | undefined {
  return value.kind === "unknown" ? undefined : value.name?.trim() || undefined;
}

function lettersOf(name: string): string {
  return name
    .split(/\s+/u, 2)
    .map((word) => word.slice(0, 1))
    .join("")
    .toUpperCase();
}

export function PersonAvatar({ value, size = "small", solid = false }: PersonAvatarProps) {
  const agent = value.kind === "agent";
  const name = personName(value);
  const photo = name !== undefined && !agent ? value.avatarUrl : undefined;
  const letters = value.initials ?? (name === undefined ? undefined : lettersOf(name));
  return (
    <span
      aria-hidden="true"
      className={`grid shrink-0 place-content-center place-items-center overflow-hidden font-semibold whitespace-nowrap ${SIZES[size]} ${agent ? "rounded-md" : "rounded-full"} ${solid ? "bg-page-ink text-page-paper" : "bg-surface-muted-strong text-text-muted"}`}
      data-person-avatar=""
    >
      {photo !== undefined ? (
        <img alt="" className="size-full object-cover" src={photo} />
      ) : (
        (letters ?? (agent ? <KindGlyph kind="agent" /> : "?"))
      )}
    </span>
  );
}
