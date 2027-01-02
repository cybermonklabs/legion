-- pgmigrate:non-transactional
-- graph_tuples holds one row for each thing that an event says: the two ends, the kind, and whether
-- it is asserted. graph_tuples_once and graph_tuples_value_once keep that rule with the texts
-- themselves as their keys. This index keeps it with a digest of them, so it is much smaller, and the
-- store drops the two older ones once it stands (store/retired_indexes.go).
--
-- The digest reads the lengths of the texts before the texts. Without them, two rows that differ only
-- in where one text ends and the next begins would have one key, and the second would not be stored.
--
-- Build it only once no server runs, or can come back, whose writes name the columns of the two older
-- indexes as their conflict target: beside this index such a write can fail with SQLSTATE 23505.
--
-- The build reads the whole table and holds back no read or write. On a table over 64 MiB the
-- background job runs it while the release serves (store/background-index-builds.md). The two older
-- indexes stand until it is done, so the rule holds all the time.
create unique index concurrently if not exists graph_tuples_repeat_key
    on public.graph_tuples (source_event, (md5(octet_length(from_kind)::text || ' ' || octet_length(from_id)::text || ' ' || octet_length(kind)::text || ' ' || octet_length(to_kind)::text || ' ' || asserted::text || ' ' || from_kind || from_id || kind || to_kind || to_id)::uuid))
    where source_event <> 0;
