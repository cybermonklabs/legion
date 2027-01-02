import subprocess,sys
root,which=sys.argv[1:3]
src=root+"/packages/dispatch/web/src/"
subprocess.run(["git","-C",root,"checkout","--","."],check=True)
def swap(path,old,new):
    s=open(src+path).read()
    assert s.count(old)==1,(path,old,s.count(old))
    open(src+path,"w").write(s.replace(old,new))
if which=="1":
    swap("api/issue-pages.ts","if (only.next === null && rows.size === only.total) return inOrder();","if (rows.size >= 0) return inOrder();")
    swap("api/issue-pages.ts",'const countsFirst = statuses.length > 1 && !filters.pinned && context.purpose !== "background";',"const countsFirst = false;")
    swap("features/agents/AgentMessageComposer.tsx",'...(text === "" ? {} : { q: text })','...{}')
    swap("features/agents/AgentMessageComposer.tsx","open && !waits && list.hasNextPage && (atEnd || (shown < ISSUE_ROWS && !list.isError));","open && !waits && list.hasNextPage && atEnd;")
    swap("features/agents/AgentMessageComposer.tsx","const closed = chosen.data === null;",'const closed = issueKey !== "" && list.data !== undefined && !rows.has(issueKey);')
    swap("api/issue-list-refresh.ts","key, limit: key.length, sort","key, sort")
elif which=="2":
    swap("api/issue-pages.ts","    if (rows.size === counted) return inOrder();","    return inOrder();")
    swap("features/project/board-cache.ts","const doubted = foundNone && !listed;","const doubted = false && foundNone && !listed;")
    swap("api/event-refresh.ts","const rows = rowsNamedBy(event, key);","const rows = undefined as ReturnType<typeof rowsNamedBy>;")
print(subprocess.run(["git","-C",root,"diff","--stat"],capture_output=True,text=True).stdout)
