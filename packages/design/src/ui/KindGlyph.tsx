import { Sign } from "../forms/Sign";

const GLYPHS = {
  agent:
    "M1024 -1565Q1155.2 -876.2 1844 -745Q1155.2 -613.8 1024 75Q892.8 -613.8 204 -745Q892.8 -876.2 1024 -1565Z",
  approval: "M340.5 -669L457.5 -789L838.5 -415L1628.5 -1201L1749.5 -1082L838.5 -173Z",
  comment:
    "M393.4 -522.8C393.4 -772.8 657.3 -1175.6 921.2 -1245C865.7 -1092.2 752.3 -881 766.2 -783.8A277.8 277.8 0 1 1 393.4 -522.8ZM1099 -522.8C1099 -772.8 1362.9 -1175.6 1626.8 -1245C1571.2 -1092.2 1457.9 -881 1471.8 -783.8A277.8 277.8 0 1 1 1099 -522.8Z",
  decision: "M2002 -744L1030 232L46 -744L1030 -1722Z",
  handoff:
    "M1130 -307L1130 -1181L1567 -744ZM171 -663L171 -827L1267 -827L1267 -663ZM1713 -309L1713 -1181L1877 -1181L1877 -309Z",
  message:
    "M164 -125L164 -1365L1884 -1365L1884 -125ZM511 -1197L1024 -790.2L1537 -1197ZM332 -293L1716 -293L1716 -1124.6L1024 -575.8L332 -1124.6Z",
  question:
    "M883.5 -449L883.5 -460Q883.5 -597 910 -671.5Q936.5 -746 986.5 -789.5Q1036.5 -833 1105.5 -874Q1171.5 -914 1216.5 -975.5Q1261.5 -1037 1261.5 -1124Q1261.5 -1194 1229 -1244.5Q1196.5 -1295 1141.5 -1323Q1086.5 -1351 1018.5 -1351Q959.5 -1351 905 -1326.5Q850.5 -1302 814.5 -1250Q778.5 -1198 772.5 -1115L582.5 -1115Q587.5 -1241 647 -1329Q706.5 -1417 803.5 -1463.5Q900.5 -1510 1018.5 -1510Q1148.5 -1510 1244 -1459.5Q1339.5 -1409 1392.5 -1320Q1445.5 -1231 1445.5 -1117Q1445.5 -996 1392.5 -910Q1339.5 -824 1242.5 -765Q1178.5 -726 1139 -689.5Q1099.5 -653 1082 -601Q1064.5 -549 1064.5 -460L1064.5 -449ZM976.5 13Q920.5 13 881 -26.5Q841.5 -66 841.5 -121Q841.5 -177 881 -216.5Q920.5 -256 976.5 -256Q1032.5 -256 1071.5 -216.5Q1110.5 -177 1110.5 -121Q1110.5 -66 1071.5 -26.5Q1032.5 13 976.5 13Z",
} as const satisfies Readonly<Record<string, string>>;

export type KindGlyphName = keyof typeof GLYPHS;

export const KIND_GLYPH_NAMES = Object.keys(GLYPHS) as readonly KindGlyphName[];

export function KindGlyph({ kind }: { readonly kind: KindGlyphName }) {
  return (
    <>
      <Sign
        className="inline-block size-[1em] shrink-0 align-[-0.125em]"
        data-kind-glyph={kind}
        data-signs-set="after"
        sign={kind === "agent" ? "author-agent" : kind}
      />
      <svg
        aria-hidden="true"
        className="inline-block h-[1.21em] w-[1em] shrink-0 align-[-0.2412em]"
        data-signs-set="before"
        fill="currentColor"
        viewBox="0 -1984 2048 2478"
      >
        <path d={GLYPHS[kind]} />
      </svg>
    </>
  );
}
