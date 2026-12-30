-- replaces: 0123_comments_block_grammar_trigger.up.sql sha256:195432830f26b384814006287fa2b1d10607bdb36e8d7530b0c953f4ab578797
-- replaces: 0123_comments_block_grammar_trigger.up.sql sha256:374052dd0714e3046f912b28712c204b35c5efa7bd388338455b6843c9c9d26f
-- replaces: 0123_comments_block_grammar_trigger.up.sql sha256:dbdaffafc2ef3df35063c55645690d4a60ea3ffb0fcb7ce14c07b7b7c6e9dcb7
create trigger comments_block_grammar_owed after insert or update of body on comments
  for each row when (new.body like '%#b-%') execute function block_grammar_owe('comment');
