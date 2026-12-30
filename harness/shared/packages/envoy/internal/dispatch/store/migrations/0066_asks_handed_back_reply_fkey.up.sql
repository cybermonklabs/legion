-- replaces: 0066_asks_handed_back_reply_fkey.up.sql sha256:f2b34807389adc9846f8c2d76ab2b2b532db66742063efed81721403e1871b11
-- replaces: 0066_asks_handed_back_reply_fkey.up.sql sha256:a073457816da87a24a5552b00f75ab8844cad0ae95ab34e3b5fdd3b5e4c2ab84
-- replaces: 0066_asks_handed_back_reply_fkey.up.sql sha256:ea910f94d9eb204fb7c1d742f375d491e8274ab2dd6bf6c089b80854d2cdacb8
-- replaces: 0066_asks_handed_back_reply_fkey.up.sql sha256:31b51de6069fac6eb1bf12bdb55d81138f8ddff69180d11fe89455b8d7d5d469
set local lock_timeout = '500ms';

alter table asks
    add constraint asks_handed_back_reply_id_fkey foreign key (handed_back_reply_id) references comments(id);
