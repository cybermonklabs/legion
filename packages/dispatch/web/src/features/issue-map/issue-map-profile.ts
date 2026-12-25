export const MAP_CONTENT_LEFT = 44;
export const MAP_PADDING = 12;
export const MAP_TILE_GAP = 8;

export interface MapProfile {
  readonly compact: boolean;
  readonly columns: number;
  readonly tileWidth: number;
}

export function mapTileSize(profile: MapProfile): { width: number; height: number } {
  return { width: profile.tileWidth, height: profile.compact ? 44 : 38 };
}

export function mapProfile(width: number): MapProfile {
  const compact = width < 580;
  const space = width - MAP_CONTENT_LEFT - MAP_PADDING;
  const minimumWidth = compact ? 136 : 116;
  const columns = Math.max(
    1,
    Math.min(7, Math.floor((space + MAP_TILE_GAP) / (minimumWidth + MAP_TILE_GAP)))
  );
  const tileWidth = compact
    ? minimumWidth
    : Math.min(152, Math.floor((space - (columns - 1) * MAP_TILE_GAP) / columns));
  return { compact, columns, tileWidth };
}
