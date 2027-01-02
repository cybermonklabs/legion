import { Button } from "../ui/Button";
import { Collapsible } from "../ui/Collapsible";
import { CopyButton } from "../ui/CopyButton";
import { IconButton } from "../ui/IconButton";
import type { IconName } from "../ui/icons";
import { Menu, MenuItem, MenuPopup, MenuTrigger } from "../ui/Menu";

export interface ButtonActionValue {
  readonly kind: "button";
  readonly label: string;
  readonly onPress: () => void;
  readonly variant?: "primary" | "secondary" | "ghost";
  readonly icon?: IconName;
  readonly disabled?: boolean;
  readonly pending?: boolean;
  readonly refusal?: string;
}

export interface CopyActionValue {
  readonly kind: "copy";
  readonly label: string;
  readonly text: string;
}

export interface MenuActionValue {
  readonly kind: "menu";
  readonly label: string;
  readonly items: readonly {
    readonly label: string;
    readonly onPress: () => void;
    readonly disabled?: boolean;
  }[];
}

export type ActionValue = ButtonActionValue | CopyActionValue | MenuActionValue;
export type StatusTone = "muted" | "attention" | "progress" | "success" | "danger";

export interface StatusMessageValue {
  readonly word: string;
  readonly tone?: StatusTone;
  readonly detail?: string;
  readonly action?: ButtonActionValue;
  readonly role?: "status" | "alert";
}

export interface NoticeValue {
  readonly tone: StatusTone;
  readonly words: string;
  readonly action?: ButtonActionValue;
}

const STATUS_TONES: Readonly<Record<StatusTone, string>> = {
  muted: "text-text-muted",
  attention: "text-attention-text",
  progress: "text-progress",
  success: "text-success",
  danger: "text-danger",
};

function ButtonAction({ action }: { readonly action: ButtonActionValue }) {
  const refusal = action.refusal ?? (action.disabled ? "This action is unavailable." : undefined);
  return (
    <Button
      {...(action.icon === undefined ? {} : { icon: action.icon })}
      {...(refusal === undefined ? {} : { refused: refusal })}
      onClick={action.onPress}
      pending={action.pending ?? false}
      variant={action.variant ?? "ghost"}
    >
      {action.label}
    </Button>
  );
}

export function MenuAction({
  action,
  onOpenChange,
}: {
  readonly action: MenuActionValue;
  readonly onOpenChange?: (open: boolean) => void;
}) {
  const occurrences = new Map<string, number>();
  return (
    <Menu {...(onOpenChange === undefined ? {} : { onOpenChange })}>
      <MenuTrigger render={<IconButton icon="more" label={action.label} />} />
      <MenuPopup align="end" aria-label={action.label}>
        {action.items.map((item) => {
          const occurrence = occurrences.get(item.label) ?? 0;
          occurrences.set(item.label, occurrence + 1);
          return (
            <MenuItem
              disabled={item.disabled ?? false}
              key={`${occurrence}:${item.label}`}
              onClick={item.onPress}
            >
              {item.label}
            </MenuItem>
          );
        })}
      </MenuPopup>
    </Menu>
  );
}

export function PlaceActions({ actions }: { readonly actions: readonly ActionValue[] }) {
  const occurrences = new Map<string, number>();
  return (
    <>
      {actions.map((action) => {
        const name = `${action.kind}:${action.label}`;
        const occurrence = occurrences.get(name) ?? 0;
        occurrences.set(name, occurrence + 1);
        const key = `${occurrence}:${name}`;
        return action.kind === "copy" ? (
          <CopyButton copiedMark key={key} label={action.label} text={action.text} />
        ) : action.kind === "menu" ? (
          <MenuAction key={key} action={action} />
        ) : (
          <ButtonAction key={key} action={action} />
        );
      })}
    </>
  );
}

export function PlaceStatusMessage({ message }: { readonly message: StatusMessageValue }) {
  const tone = STATUS_TONES[message.tone ?? "muted"];
  return (
    <>
      <span className={`text-xs ${tone}`} role={message.role}>
        {message.word}
      </span>
      {message.detail === undefined ? null : (
        <Collapsible label={`Details: ${message.word}`}>
          <p className="text-xs wrap-break-word text-text">{message.detail}</p>
        </Collapsible>
      )}
      {message.action === undefined ? null : <ButtonAction action={message.action} />}
    </>
  );
}
