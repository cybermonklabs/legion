import { IconButton } from "../ui/IconButton";
import { Menu, MenuItem, MenuPopup, MenuTrigger } from "../ui/Menu";
import type { MenuActionValue } from "./places";

export default function MenuAction({ action }: { readonly action: MenuActionValue }) {
  const occurrences = new Map<string, number>();
  return (
    <Menu>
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
