-- 20261206230535_audit_projection_spans.up.sql
--
-- audit_projection_spans_v1 is the native half of audit projection v1 (package audit's
-- ProjectionSpan and the store's AuditProjection): given the already selected immutable columns of
-- one audit row, it returns the row as bounded structural spans, the rows of one SCROLL cursor that
-- a caller fill reads by position. It reads no table, audit included, and writes nothing: it is
-- STABLE, not VOLATILE (convert_to, which it calls, is STABLE), so a backward FETCH of a cursor over
-- it replays the same rows, and its answer depends on its arguments alone.
--
-- What it returns. One header row (record_kind 0) whose eight bigint columns are the exact count of
-- span rows of each segment, in segment order, descriptors, payload pieces and the segment's end
-- included; its span columns are NULL. Then the span rows (record_kind 1), every column fixed
-- width but data: segment (0 xact_id, 1 kind, 2 enrollment_id, 3 request_id, 4 grant_id, 5 actor,
-- 6 detail, 7 facts), ordinal (descriptors and payload pieces counted together from 0 within the
-- segment), sequence (descriptors counted from 0 within the segment), piece (-1 for a descriptor),
-- byte_offset, span_kind (0 object open, 1 object close, 2 array open, 3 array close, 4 key,
-- 5 string, 6 number, 7 boolean, 8 JSON null, 9 SQL NULL, 10 the segment's end), scalar_length
-- and piece_bytes (a key, string or number descriptor's byte length and piece width, 0 elsewhere),
-- boolean_value, and data, a payload piece's bytes, NULL on a descriptor. These numbers are
-- audit.ProjectionSegment's and audit.SpanKind's and part of projection v1. A caller orders by
-- (record_kind, segment, ordinal), so the header is native row 1 and a segment's ordinal 0 is
-- native row 2 plus the counts of the segments before it.
--
-- How it reads a value. A key, string or number is its decoded UTF-8 bytes: JSONB's own text of a
-- number (numeric's, so no float conversion), a string's and a key's text unescaped, the text of an
-- xid8 or a uuid column, a text column as stored. Its descriptor declares its length and the piece
-- width, 262144 bytes, and its pieces follow: piece i holds bytes [i*262144, min((i+1)*262144,
-- length)), so a piece's data is at most 256 KiB and an empty scalar has no piece. SQL NULL is
-- span 9, distinct from JSON null, 8. A JSONB container is walked iteratively, never through its
-- text: a stack of pending items holds the unvisited siblings of each open container, which are
-- disjoint subtrees, so what it holds stays within the size of the value however deep it nests.
-- An object's keys come in JSONB's storage order, length and then bytes, as jsonb_each gives them.
--
-- Rights. EXECUTE is revoked from PUBLIC, as for the expansion's helpers (20261206180444), and the
-- role split grants it to the serving role; it runs under the search path 0047 gives its guards,
-- pg_catalog, the broker's schema, pg_temp.

create function audit_projection_spans_v1(
  source_xact_id xid8, source_kind text, source_enrollment_id uuid, source_request_id uuid,
  source_grant_id uuid, source_actor text, source_detail jsonb, source_facts jsonb
) returns table (
  record_kind smallint, segment smallint, ordinal bigint, sequence bigint, piece bigint,
  byte_offset bigint, span_kind smallint, scalar_length bigint, piece_bytes integer,
  boolean_value boolean, data bytea,
  xact_id_spans bigint, kind_spans bigint, enrollment_id_spans bigint, request_id_spans bigint,
  grant_id_spans bigint, actor_spans bigint, detail_spans bigint, facts_spans bigint
) language plpgsql stable as $$
declare
  piece_size constant integer := 262144;
  counts bigint[] := array[0, 0, 0, 0, 0, 0, 0, 0];
  next_ordinal bigint;
  next_sequence bigint;
  -- The pending items: 0 a JSONB value (pending_value), 1 an object key (pending_text), 2 an
  -- object's close, 3 an array's close, 4 a column's text (pending_text), 5 a SQL NULL column.
  pending_kind smallint[] := '{}';
  pending_value jsonb[] := '{}';
  pending_text text[] := '{}';
  top integer;
  item_kind smallint;
  item jsonb;
  item_text text;
  item_type text;
  child_key text;
  child jsonb;
  descriptor_kind smallint;
  descriptor_flag boolean;
  scalar_kind smallint;
  scalar_bytes bytea;
  scalar_length_bytes bigint;
  pieces integer;
begin
  for column_segment in 0..7 loop
    next_ordinal := 0;
    next_sequence := 0;
    top := 1;
    if column_segment < 6 then
      pending_text[1] := case column_segment
        when 0 then source_xact_id::text when 1 then source_kind when 2 then source_enrollment_id::text
        when 3 then source_request_id::text when 4 then source_grant_id::text else source_actor end;
      pending_kind[1] := case when pending_text[1] is null then 5 else 4 end;
    else
      pending_value[1] := case column_segment when 6 then source_detail else source_facts end;
      pending_kind[1] := case when pending_value[1] is null then 5 else 0 end;
    end if;
    while top > 0 loop
      item_kind := pending_kind[top];
      item := pending_value[top];
      item_text := pending_text[top];
      pending_value[top] := null;
      pending_text[top] := null;
      top := top - 1;
      descriptor_kind := null;
      descriptor_flag := false;
      scalar_kind := null;
      if item_kind = 0 then
        item_type := jsonb_typeof(item);
        if item_type = 'object' then
          descriptor_kind := 0;
          top := top + 1;
          pending_kind[top] := 2;
          for child_key, child in
            select e.k, e.v from jsonb_each(item) with ordinality as e(k, v, n) order by e.n desc
          loop
            top := top + 1;
            pending_kind[top] := 0;
            pending_value[top] := child;
            top := top + 1;
            pending_kind[top] := 1;
            pending_text[top] := child_key;
          end loop;
        elsif item_type = 'array' then
          descriptor_kind := 2;
          top := top + 1;
          pending_kind[top] := 3;
          for child in
            select e.v from jsonb_array_elements(item) with ordinality as e(v, n) order by e.n desc
          loop
            top := top + 1;
            pending_kind[top] := 0;
            pending_value[top] := child;
          end loop;
        elsif item_type = 'string' then
          scalar_kind := 5;
          item_text := item #>> '{}';
        elsif item_type = 'number' then
          scalar_kind := 6;
          item_text := item #>> '{}';
        elsif item_type = 'boolean' then
          descriptor_kind := 7;
          descriptor_flag := item::boolean;
        else
          descriptor_kind := 8;
        end if;
        item := null;
        child := null;
      elsif item_kind = 1 then
        scalar_kind := 4;
      elsif item_kind = 2 then
        descriptor_kind := 1;
      elsif item_kind = 3 then
        descriptor_kind := 3;
      elsif item_kind = 4 then
        scalar_kind := 5;
      else
        descriptor_kind := 9;
      end if;

      record_kind := 1;
      segment := column_segment;
      ordinal := next_ordinal;
      sequence := next_sequence;
      piece := -1;
      byte_offset := 0;
      boolean_value := descriptor_flag;
      data := null;
      if scalar_kind is null then
        span_kind := descriptor_kind;
        scalar_length := 0;
        piece_bytes := 0;
        return next;
        next_ordinal := next_ordinal + 1;
      else
        scalar_bytes := convert_to(item_text, 'UTF8');
        item_text := null;
        scalar_length_bytes := octet_length(scalar_bytes);
        span_kind := scalar_kind;
        scalar_length := scalar_length_bytes;
        piece_bytes := piece_size;
        return next;
        next_ordinal := next_ordinal + 1;
        scalar_length := 0;
        piece_bytes := 0;
        pieces := ((scalar_length_bytes + piece_size - 1) / piece_size)::integer;
        for piece_index in 0..pieces - 1 loop
          ordinal := next_ordinal;
          piece := piece_index;
          byte_offset := piece_index::bigint * piece_size;
          data := substring(scalar_bytes from piece_index * piece_size + 1 for piece_size);
          return next;
          next_ordinal := next_ordinal + 1;
        end loop;
        data := null;
        scalar_bytes := null;
      end if;
      next_sequence := next_sequence + 1;
    end loop;

    record_kind := 1;
    segment := column_segment;
    ordinal := next_ordinal;
    sequence := next_sequence;
    piece := -1;
    byte_offset := 0;
    span_kind := 10;
    scalar_length := 0;
    piece_bytes := 0;
    boolean_value := false;
    data := null;
    return next;
    counts[column_segment + 1] := next_ordinal + 1;
  end loop;

  record_kind := 0;
  segment := null;
  ordinal := null;
  sequence := null;
  piece := null;
  byte_offset := null;
  span_kind := null;
  scalar_length := null;
  piece_bytes := null;
  boolean_value := null;
  data := null;
  xact_id_spans := counts[1];
  kind_spans := counts[2];
  enrollment_id_spans := counts[3];
  request_id_spans := counts[4];
  grant_id_spans := counts[5];
  actor_spans := counts[6];
  detail_spans := counts[7];
  facts_spans := counts[8];
  return next;
end
$$;

revoke execute on function audit_projection_spans_v1(xid8, text, uuid, uuid, uuid, text, jsonb, jsonb) from public;

do $$
begin
  execute format('alter function %I.audit_projection_spans_v1(xid8, text, uuid, uuid, uuid, text, jsonb, jsonb) set search_path = pg_catalog, %I, pg_temp', current_schema(), current_schema());
end
$$;
