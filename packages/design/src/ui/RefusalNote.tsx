import type { ComponentPropsWithoutRef, MouseEvent, ReactNode, Ref } from "react";
import { Button } from "./Button";
import { PaletteScope } from "./PaletteScope";

export interface RefusalPress {
  readonly held?: boolean | undefined;
  readonly label: string;
  readonly marks?: Readonly<Record<`data-${string}`, string>> | undefined;
  readonly name?: string | undefined;
  readonly onPress: (event: MouseEvent<HTMLButtonElement>) => void;
  readonly ref?: Ref<HTMLButtonElement> | undefined;
  readonly refused?: string | undefined;
}

export type RefusalNoteProps = Omit<ComponentPropsWithoutRef<"div">, "children" | "role"> & {
  readonly alert?: boolean;
  readonly discard?: (RefusalPress & { readonly look: "button" | "link" }) | undefined;
  readonly palette?: "page" | undefined;
  readonly retry?: RefusalPress | undefined;
  readonly times?: number | undefined;
  readonly tone?: string | undefined;
} & (
    | { readonly children: ReactNode; readonly words?: never }
    | { readonly children?: never; readonly words: string }
  );

function NotePress({
  palette,
  press: { held = false, label, marks, name, onPress, ref, refused },
  variant = "link",
}: {
  readonly palette: "page" | undefined;
  readonly press: RefusalPress;
  readonly variant?: "link" | "secondary-compact";
}) {
  return (
    <PaletteScope name={palette ?? null}>
      <Button
        {...marks}
        {...(refused === undefined ? {} : { refused })}
        aria-label={name}
        onClick={onPress}
        pending={held}
        ref={ref}
        variant={variant}
      >
        {label}
      </Button>
    </PaletteScope>
  );
}

export function RefusalNote({
  alert = false,
  children,
  className = "",
  discard,
  palette,
  retry,
  times,
  tone = palette === "page" ? "text-page-failed" : "text-danger",
  words,
  ...line
}: RefusalNoteProps) {
  const role = alert ? "alert" : undefined;
  const onPage = palette === "page";
  const inLine = discard?.look === "link" ? discard : undefined;
  const apart = discard?.look === "button" ? discard : undefined;
  const said = `flex flex-wrap items-center gap-3 text-sm ${onPage ? "" : tone}`;
  const parts = (
    <>
      {children ?? (
        <p
          className={`wrap-anywhere whitespace-pre-line ${onPage ? tone : ""}`}
          key={times}
          role={onPage ? role : undefined}
        >
          {words}
        </p>
      )}
      {retry === undefined && inLine === undefined ? null : (
        <span className="flex shrink-0 items-center gap-3 any-pointer-coarse:min-h-11">
          {retry === undefined ? null : <NotePress palette={palette} press={retry} />}
          {inLine === undefined ? null : <NotePress palette={palette} press={inLine} />}
        </span>
      )}
    </>
  );
  if (apart === undefined) {
    return (
      <div {...line} className={`${className} ${said}`} role={onPage ? undefined : role}>
        {parts}
      </div>
    );
  }
  return (
    <div {...line} className={`${className} flex flex-wrap items-center gap-3`}>
      <div className={said} role={onPage ? undefined : role}>
        {parts}
      </div>
      <NotePress palette={palette} press={apart} variant="secondary-compact" />
    </div>
  );
}
