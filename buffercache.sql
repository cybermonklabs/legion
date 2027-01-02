create extension if not exists pg_buffercache; select 'pg_buffercache ' || extversion from pg_extension where extname = 'pg_buffercache';
