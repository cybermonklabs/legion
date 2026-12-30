set local lock_timeout = '500ms';
-- Only the five kinds meaning_vectors_owner resolves have vectors. The enqueue upserts list
-- project_key on every text change, so the relabel trigger runs only when a value changes. A
-- write that sets or changes a vector runs the per-row sync; a statement that clears vectors or
-- deletes rows runs one statement-level pass over its transition tables.
create trigger meaning_vectors_insert after insert on public.embeddings
for each row when (new.embedding is not null and new.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part'))
execute function public.meaning_vectors_embedding_insert();
create trigger meaning_vectors_update after update of embedding, model on public.embeddings
for each row when (new.embedding is not null and new.model is not null
  and new.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part'))
execute function public.meaning_vectors_embedding_update();
create trigger meaning_vectors_clear after update on public.embeddings
referencing old table as old_rows new table as new_rows
for each statement execute function public.meaning_vectors_embedding_clear_stmt();
create trigger meaning_vectors_relabel after update of kind, id, project_key on public.embeddings
for each row when ((old.kind, old.id, old.project_key) is distinct from (new.kind, new.id, new.project_key)
  and (old.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
    or new.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')))
execute function public.meaning_vectors_embedding_update();
create trigger meaning_vectors_delete after delete on public.embeddings
referencing old table as deleted
for each statement execute function public.meaning_vectors_embedding_delete_stmt();
create trigger meaning_vectors_truncate after truncate on public.embeddings
for each statement execute function public.meaning_vectors_embedding_truncate();
