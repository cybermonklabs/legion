import { ICONS, type IconName, OWN_STROKE, SOLID_ICONS } from "./icons";

export function Icon({
  name,
  filled = false,
  turned = false,
}: {
  readonly name: IconName;
  readonly filled?: boolean;
  readonly turned?: boolean;
}) {
  const solid = SOLID_ICONS.has(name);
  return (
    <svg
      aria-hidden="true"
      className={turned ? "size-4 shrink-0 rotate-180" : "size-4 shrink-0"}
      data-icon={name}
      fill={solid || filled ? "currentColor" : "none"}
      stroke={solid ? "none" : "currentColor"}
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth={OWN_STROKE[name] ?? 1.5}
      viewBox="0 0 16 16"
    >
      {ICONS[name].map((path) => (
        <path d={path} key={path} />
      ))}
    </svg>
  );
}
