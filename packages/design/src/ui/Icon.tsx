import { DOT_STROKE, ICONS, type IconName } from "./icons";

export function Icon({ name }: { readonly name: IconName }) {
  return (
    <svg
      aria-hidden="true"
      className="size-4 shrink-0"
      data-icon={name}
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth={DOT_STROKE[name] ?? 1.5}
      viewBox="0 0 16 16"
    >
      {ICONS[name].map((path) => (
        <path d={path} key={path} />
      ))}
    </svg>
  );
}
