package apitest

import (
	"fmt"
	"math"
	"strconv"
	"time"
)

func (s *referencesAccessSeeder) inventoryScalars() (map[string]*time.Time, map[string]int64) {
	s.t.Helper()
	times, sequences := map[string]*time.Time{}, map[string]int64{}
	tx := s.begin("inventory the references seed's stored scalars")
	defer tx.Rollback(s.t.Context())
	rows, err := tx.Query(s.t.Context(), `
		with sources (identity, fields) as (
			select 'issues/' || key, jsonb_build_object('created_at', created_at) from issues
			union all
			select 'artifacts/' || id::text, jsonb_build_object('created_at', created_at) from artifacts
			union all
			select 'artifact_versions/' || artifact_id::text || '/' || number::text,
			       jsonb_build_object('created_at', created_at) from artifact_versions
			union all
			select 'artifact_deletions/' || artifact_id::text,
			       jsonb_build_object('deleted_at', deleted_at) from artifact_deletions
			union all
			select 'asks/' || id::text, jsonb_build_object('created_at', created_at, 'edited_at', edited_at) from asks
			union all
			select 'comments/' || id::text,
			       jsonb_build_object('created_at', created_at, 'edited_at', edited_at, 'deleted_at', deleted_at) from comments
			union all
			select 'messages/' || id::text,
			       jsonb_build_object('created_at', created_at, 'edited_at', edited_at, 'deleted_at', deleted_at) from messages
			union all
			select 'graph_nodes/' || jsonb_build_array(kind, id)::text,
			       jsonb_build_object('made_at', made_at) from graph_nodes
			union all
			select 'document_blocks/' || jsonb_build_array(artifact_id, block_id)::text,
			       jsonb_build_object('created_at', created_at, 'changed_at', changed_at) from document_blocks
			union all
			select 'comment_blocks/' || jsonb_build_array(comment_id, block_id)::text,
			       jsonb_build_object('created_at', created_at, 'made_at', made_at, 'changed_at', changed_at, 'removed_at', removed_at) from comment_blocks
			union all
			select 'message_blocks/' || jsonb_build_array(message_id, block_id)::text,
			       jsonb_build_object('created_at', created_at, 'made_at', made_at, 'changed_at', changed_at, 'removed_at', removed_at) from message_blocks
			union all
			select 'ask_blocks/' || jsonb_build_array(ask_id, block_id)::text,
			       jsonb_build_object('created_at', created_at, 'made_at', made_at, 'changed_at', changed_at, 'removed_at', removed_at) from ask_blocks
			union all
			select 'refs/' || jsonb_build_array(from_kind, from_id, kind, to_kind, to_id)::text,
			       jsonb_build_object('created_at', created_at) from refs
			union all
			select 'block_refs/' || jsonb_build_array(artifact_id, block_id, kind, to_kind, to_id)::text,
			       jsonb_build_object('created_at', created_at) from block_refs
			union all
			select 'comment_block_refs/' || jsonb_build_array(comment_id, block_id, kind, to_kind, to_id)::text,
			       jsonb_build_object('created_at', created_at) from comment_block_refs
			union all
			select 'message_block_refs/' || jsonb_build_array(message_id, block_id, kind, to_kind, to_id)::text,
			       jsonb_build_object('created_at', created_at) from message_block_refs
			union all
			select 'ask_block_refs/' || jsonb_build_array(ask_id, block_id, kind, to_kind, to_id)::text,
			       jsonb_build_object('created_at', created_at) from ask_block_refs
			union all
			select 'issue_links/' || jsonb_build_array(issue_key, kind, target_key)::text,
			       jsonb_build_object('created_at', created_at) from issue_links
			union all
			select 'ask_followers/' || jsonb_build_array(ask_id, session_id)::text,
			       jsonb_build_object('since', since) from ask_followers
			union all
			select 'architecture_snapshots/' || jsonb_build_array(project_key, commit)::text,
			       jsonb_build_object('imported_at', imported_at) from architecture_snapshots
			union all
			select 'issue_components/' || issue_key, jsonb_build_object('updated_at', updated_at) from issue_components
			union all
			select 'component_facts/' || jsonb_build_array(project_key, id)::text,
			       jsonb_build_object('made_at', made_at, 'changed_at', changed_at) from component_facts
			union all
			select 'check_results/' || id::text, jsonb_build_object('created_at', created_at) from check_results
		)
		select identity || '/' || field.key, field.value::timestamptz
		from sources cross join lateral jsonb_each_text(fields) field`)
	if err != nil {
		s.t.Fatalf("inventory the references seed's stored times: %v", err)
	}
	for rows.Next() {
		var identity string
		var at *time.Time
		if err := rows.Scan(&identity, &at); err != nil {
			rows.Close()
			s.t.Fatalf("read a stored scalar time: %v", err)
		}
		if at != nil {
			*at = at.UTC()
		}
		identity = s.world.scalarIdentity(identity)
		if held, found := times[identity]; found && ((held == nil) != (at == nil) || held != nil && !held.Equal(*at)) {
			rows.Close()
			s.t.Fatalf("stored time identity %s names both %v and %v", identity, held, at)
		}
		times[identity] = at
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		s.t.Fatalf("read the references seed's stored times: %v", err)
	}
	rows, err = tx.Query(s.t.Context(), `
		select 'refs/' || jsonb_build_array(from_kind, from_id, kind, to_kind, to_id)::text || '/source_seq', source_seq
		from refs
		union all
		select 'block_refs/' || jsonb_build_array(artifact_id, block_id, kind, to_kind, to_id)::text || '/source_seq', source_seq
		from block_refs
		union all
		select 'comment_block_refs/' || jsonb_build_array(comment_id, block_id, kind, to_kind, to_id)::text || '/source_seq', source_seq
		from comment_block_refs
		union all
		select 'message_block_refs/' || jsonb_build_array(message_id, block_id, kind, to_kind, to_id)::text || '/source_seq', source_seq
		from message_block_refs
		union all
		select 'ask_block_refs/' || jsonb_build_array(ask_id, block_id, kind, to_kind, to_id)::text || '/source_seq', source_seq
		from ask_block_refs`)
	if err != nil {
		s.t.Fatalf("inventory the references seed's stored source sequences: %v", err)
	}
	for rows.Next() {
		var identity string
		var number *int64
		if err := rows.Scan(&identity, &number); err != nil {
			rows.Close()
			s.t.Fatalf("read a stored source sequence: %v", err)
		}
		value := int64(math.MinInt64)
		if number != nil {
			value = *number
		}
		identity = s.world.scalarIdentity(identity)
		if held, found := sequences[identity]; found && held != value {
			rows.Close()
			s.t.Fatalf("stored source sequence identity %s names both %d and %d", identity, held, value)
		}
		sequences[identity] = value
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		s.t.Fatalf("read the references seed's stored source sequences: %v", err)
	}
	rows, err = tx.Query(s.t.Context(), `
		select seq, jsonb_build_array(from_kind, from_id, kind, to_kind, to_id, asserted)::text, at, legacy_source_seq
		from graph_tuples order by seq`)
	if err != nil {
		s.t.Fatalf("inventory the references seed's stored tuple scalars: %v", err)
	}
	tupleOccurrences := map[string]int{}
	for rows.Next() {
		var seq int64
		var relation string
		var at time.Time
		var sequence *int64
		if err := rows.Scan(&seq, &relation, &at, &sequence); err != nil {
			rows.Close()
			s.t.Fatalf("read a stored tuple scalar: %v", err)
		}
		write := "before seed"
		for _, mark := range s.world.marks {
			if seq <= mark.tuple {
				break
			}
			write = mark.label
		}
		identity := s.world.scalarIdentity(fmt.Sprintf("graph_tuples/%q/%s", write, relation))
		tupleOccurrences[identity]++
		identity += "/" + strconv.Itoa(tupleOccurrences[identity])
		utc := at.UTC()
		times[identity+"/at"] = &utc
		value := int64(math.MinInt64)
		if sequence != nil {
			value = *sequence
		}
		sequences[identity+"/legacy_source_seq"] = value
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		s.t.Fatalf("read the references seed's stored tuple scalars: %v", err)
	}
	rows, err = tx.Query(s.t.Context(), `
		select id, coalesce('issue/' || issue_key, 'artifact/' || artifact_id::text, 'project/' || project_key,
		       'payload/' || coalesce(payload->>'target', payload->>'session_id', payload->>'artifact_id', payload->>'issue', payload->>'id', payload->>'name', '')),
		       type, created_at from events order by id`)
	if err != nil {
		s.t.Fatalf("inventory the references seed's stored event identities: %v", err)
	}
	occurrences := map[string]int{}
	for rows.Next() {
		var id int64
		var owner, kind string
		var at time.Time
		if err := rows.Scan(&id, &owner, &kind, &at); err != nil {
			rows.Close()
			s.t.Fatalf("read a stored event identity: %v", err)
		}
		write := "before seed"
		for _, mark := range s.world.marks {
			if id <= mark.event {
				break
			}
			write = mark.label
		}
		identity := s.world.scalarIdentity(fmt.Sprintf("events/%q/%q/%q", write, owner, kind))
		occurrences[identity]++
		identity += "/" + strconv.Itoa(occurrences[identity])
		utc := at.UTC()
		times[identity+"/created_at"] = &utc
		sequences[identity+"/id"] = id
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		s.t.Fatalf("read the references seed's stored event identities: %v", err)
	}
	return times, sequences
}
