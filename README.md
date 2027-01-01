# agent

An AI agent for 9front. It works in a folder you choose, shows you each command
before it runs, and runs it in a box built from Plan 9 namespaces.

![The Agent window in 9/UX, asking to run two commands](docs/agent.png)

It has three parts, each usable without the next:

- **`llmfs`** serves conversations with a language model as files. Ask with
  `echo`, read the answer with `cat`.
- **`agent`** is an rc script that lets the model run commands you approve.
- **The Agent window** does the same in
  [9/UX](https://github.com/progrium/9ux), with buttons and settings.

It uses [DeepSeek](https://deepseek.com) for answers and, if you like,
[Tavily](https://tavily.com) for searching the web. Both need your own key and
cost money. A practice model with made-up answers is free and needs neither.

## Before you use it

- This is young software, tested on amd64 in a QEMU virtual machine. Nobody has
  audited it. Use a VM, and keep a copy of its disk.
- Shut 9front down with `shutdown` (or `fshalt`). Switching a VM off while it writes can damage
  its disk.
- What you type, and what commands print, is sent to the model's provider. Keep
  it away from secrets.
- The box limits damage. It doesn't replace reading what you approve: see
  [The box](#the-box).
- The installer expects the user `glenda`, with home `/usr/glenda`.

## Install

`llmfs` is written in Go and has no other needs: its two libraries are included.

**With Go on 9front:**

```rc
git/clone https://github.com/0x64616e6e/agent
cd agent
go build -o llmfs .
rc ux/install
```

**With Go on another computer:** run `ux/pack` there. It builds for amd64 (set
`GOARCH` for another) and leaves `share/agent.tgz`. Bring that to 9front, then:

```rc
mkdir /tmp/n; cd /tmp/n
tar xzf /path/to/agent.tgz
rc ux/install
```

If git can't open `/mnt/web/clone`, run `webfs` first. Under rio it's usually
running already.

The installer puts programs in `/$objtype/bin` and `/rc/bin`, the rest in
`/sys/lib/agent`, and a copy of the source in `/usr/glenda/src/agent`, so that
the agent can work on itself. It also installs
[edit](https://github.com/0x64616e6e/edit), a small text editor, and
[shell](https://github.com/0x64616e6e/shell), a shell window with history and
completion that comes with the commands `shutdown`, `df` and `help`.

If 9/UX is built in `/usr/glenda/9ux`, it also builds the Agent window and
installs a `9ux` command. `9ux` starts the desktop on the machine's own screen
at 1280x800. `9ux -b on` starts it with the machine, on a CPU server, and
`9ux -b off` undoes that.

Then start the server and try it for free:

```rc
llmfs
mkdir -p $home/play
agent -m fake-tool $home/play
```

### Updating

| Type | To get |
|---|---|
| `update` | the newest release of agent, edit and shell, from GitHub; also Agent > Update |
| `update laptop` | the same from the computer that runs the VM, to try things out first |
| `update system` | the newest 9front, with 9/UX rebuilt on it |
| `update undo` | the system before the last `update system` |
| `update go` | a Go built for Plan 9, from `share/go.tgz` on the laptop, if you put one there |

Programs that are running keep running; `llmfs` changes after a restart. What
was changed in the VM's own copy is committed there first, then replaced.
`update` checks that it's GitHub that answers, with the certificates in `llmfs`.

`update laptop` takes what `ux/pack` packed. It needs this in QEMU's
`-nic user,...` option, with the full path of `ux/give`:

```
guestfwd=tcp:10.0.2.100:80-cmd:/path/to/agent/ux/give
```

`update system` builds everything in a copy, and puts it in place only when all
of it is built. The old system and kernel stay on the disk for `update undo`.
Copy the VM's disk file first all the same: `undo` needs a system that starts.

9front's own `sysupdate` brings newer source and builds nothing, and then
programs can't be compiled. Finish it with `update system`, or put the source
back with `sysback`, which keeps the newer one as the branch `newest`.

`ux/release` publishes what's committed and pushed as a new release.

## Using DeepSeek

The key lives in factotum, 9front's key keeper. Add it once per boot:

```rc
auth/factotum -g 'proto=pass service=deepseek user=api !password?'
```

It asks for the key without showing it. Then:

```rc
echo 'model deepseek' >/mnt/llm/$n/ctl
```

What you write to `prompt` and `system`, and the conversation so far, is sent
to api.deepseek.com with every message.

## Using it in a terminal

In a window where `llmfs` is mounted:

```rc
mkdir -p $home/play
agent -m fake-tool $home/play	# free, made-up
agent $home/play		# DeepSeek; costs money
```

It shows each command before running it. Answer `y`, `n`, or type what it
should do instead. `a` runs this one and everything after it without asking,
until you press Delete or leave. Delete stops the answer or the running command; ctl-d ends.

| Option | Effect |
|---|---|
| `-m model` | choose a model; `deepseek` if you don't |
| `-b tokens` | the budget; 100000 if you don't |
| `-w` | don't ask here; wait for someone to write `approve` |
| `-x command` | run one command in the box and leave; no model |

With `-w`, approve from another window or session:

```rc
mount /srv/llm /mnt/llm
cat /mnt/llm/0/call/0/arg/command
echo yes >/mnt/llm/0/call/0/approve
```

If the folder has an `AGENTS.md`, its text is sent as part of the model's
instructions at the start of each new conversation. Keep it short: the whole
conversation, instructions included, is sent with every message. Only the
first 8 KB is used. Read the file first in a project from someone else, since
it steers the agent; the approvals and the box still hold.

### In 9/UX

The window's second row:

| Setting | Choices |
|---|---|
| Project | Play (`play`), Agent (its own source), 9/UX, 9front (`/sys/src`) |
| Access | Box, Workshop, No box: below |
| Network | lets commands in the Workshop use the network |
| Budget | tokens this conversation may use: 100k, 500k, 2M, or your own from Settings |
| Settings | API keys, your own budget, and what to accept without asking |

A budget counts everything sent and received since the conversation began. If
it runs out, raise it and say `go on`: nothing is lost. Your own budget can be
`750k`, `5M`, up to `1000M`, or `0` for no limit. With no limit, only you or
the model stops it, so watch the token count when it runs without asking.

Keys go to factotum. If remembered, they're also in
`/usr/glenda/lib/agent/keys`, unencrypted, readable by you alone.

Run all and Send all accept every command or web request until you press Stop
or start a new conversation. Settings can accept them for all sessions.

### Access

| | Box | Workshop | No box |
|---|---|---|---|
| change | the project, `/tmp` | also `/sys`, `/rc`, `/amd64`, `/dist`, your home | everything |
| network | no | if you tick it | yes |
| keys, login files, other processes, disks | hidden | hidden | reachable |

- The Workshop protects against accidents and snooping, not against a
  determined program: what it installs in `/rc/bin` or `/amd64/bin` runs
  outside it the next time you use it.
- With the network, in a QEMU VM, commands can also reach services on the
  host itself, at 10.0.2.2, even those that listen only on localhost.
- No box unmounts drawterm's `/mnt/term`, the other computer's files. That prevents
  accidents; it isn't a wall. Don't use it in a drawterm session.
- Copy the VM's disk while it's off before letting it work on the system.

### Working on itself, 9/UX and 9front

Choose the project and Workshop. What the agent should know about each is in
`ux/notes`. Rebuilding `llmfs` in
the VM needs Go (`update go`) and No box: Go programs need `/proc` to
exit, so they hang in the Workshop.
If it breaks itself, `/sys/lib/agent/good` has the last version installed
from outside: copy `agent` and `9ux` to `/rc/bin`, `agentwin` and
`front.rc` to `/sys/lib/agent`, `llmfs` to `/amd64/bin`.

Long tasks cost more per step, since the whole conversation is sent each
time. Give small, definite tasks, and start a new conversation for each.
Check its patches yourself: in testing it "corrected" a right sentence in
tail(1) to a wrong one.

### Searching the web

With a [Tavily](https://tavily.com) key in factotum, the agent can also ask to
`search` the web or `fetch` one page. Without it, it isn't offered either.
Add the key once per boot, then start a new conversation:

```rc
auth/factotum -g 'proto=pass service=tavily user=api !password?'
```

- You see the exact query or address first, unless you've accepted them all.
  Then nobody checks, and an address can carry the contents of a file out.
- `llmfs` makes the request, by way of `call/N/web`: it opens only after yes,
  and once. The box still has no network and no key.
- Tavily sees the query or address. DeepSeek sees what comes back.
- A page can contain text meant to steer the agent. It's told not to obey, but
  that's no guarantee, so read what it asks to run afterwards.
- A search costs one Tavily credit; five pages cost one. The free plan has
  1,000 a month. Pages are cut at 20 KB, about 5,000 tokens.

### The box

Approved commands run in a namespace built from nothing:

- they can change only the folder you named and `/tmp`, which is thrown away;
- programs, libraries, sources and manuals are there, read-only;
- they get a copy of your shell's variables, so don't keep secrets in those;
- the network, factotum, your home, `/srv`, other processes and the
  conversation itself aren't there;
- whatever is still running when the command ends is killed.

The box limits damage, but it doesn't replace reading:

- Inside the folder a command can delete anything. Keep a copy, or use git.
- What a command prints is sent to the model's provider. Don't point the agent
  at a folder with secrets in it.
- Nothing limits processor time, memory or disk. Delete stops a runaway.
- Programs the agent builds are boxed only while it runs them. If you run one
  yourself, it has all your access.
- A job that hides on purpose could dodge the killing. It would still be
  inside the box.
- If you approve everything, nobody reads the commands. Text in a file it
  reads could then steer it. The box and the token budget still hold.
- Don't type ahead: a waiting `y` would approve something you haven't read.

## Stopping

To stop it: `kill llmfs | rc`, then `unmount /mnt/llm`.

## Good to know

- An error while answering shows up when you read `reply`, not when you write
  `prompt`: closing a file can't report an error to the shell.
- `reply` waits while anyone has `prompt` open, so it never shows the
  previous answer.
- A question that failed isn't remembered, so you can ask it again.
- Listing `/mnt/llm` is harmless, but reading everything in it
  (`grep x /mnt/llm/*`) reads `clone` and starts a conversation.
- `budget` is approximate: llmfs estimates a message's size before sending
  it. Each message resends the whole conversation, so long ones use it faster.
- While `deepseek-think` is thinking, `reply` just waits; the thinking isn't
  shown.
- No file under `/mnt/llm` shows the key, and llmfs asks factotum for it each
  time rather than keeping it.
- Conversations live in memory. Copy `log` to keep one.
- Only your user can mount it. It has no other access control yet.

## The files

`llmfs` mounts in the window you start it from. In another window or session:

```rc
mount /srv/llm /mnt/llm
```

A question and its answer:

```rc
n=`{cat /mnt/llm/clone}
echo 'why is the sky blue?' >/mnt/llm/$n/prompt
cat /mnt/llm/$n/reply
```

```
/mnt/llm/
    clone       read it: starts a conversation, gives its number
    models      the models to choose from
    0/
        ctl     read: settings and state. write: a command, below
        system  standing instructions for the model
        prompt  write a message; closing the file sends it
        reply   the answer, as it arrives; ends when the answer ends
        log     the conversation so far
        usage   tokens used
        tools   what the model may ask for
        call/   what it is asking for now, one folder per request
            0/
                name      the tool
                arg/      its arguments, one file each
                approve   write: yes, no, or no and a reason. read: waits for that
                result    write the outcome; opens only after yes
                web       for search and fetch: makes the request, once, after yes
```

Commands for `ctl`:

| Command | Effect |
|---|---|
| `model fake-slow` | choose a model |
| `budget 20000` | most tokens to use in all; starts at 100000, `0` is no limit |
| `stop` | end the answer; what arrived is kept |
| `clear` | forget the messages, keep the settings |
| `close` | remove the conversation |

Models:

| Name | What it is |
|---|---|
| `fake` | made-up answers, for trying the files |
| `fake-slow` | the same, a word a second, for trying `stop` |
| `fake-broken` | fails halfway, for trying errors |
| `fake-tool` | asks to run a harmless command, for trying `agent` |
| `deepseek` | DeepSeek Flash without thinking; costs money |
| `deepseek-think` | the same, thinking first; slower, costs more |

## Source

| File | Job |
|---|---|
| `agent` | the loop, the questions and the box |
| `ux/agentwin.c` | the 9/UX window |
| `ux/front.rc` | what `agent` does differently in that window |
| `ux/9ux`, `ux/install` | the `9ux` command, and the installer |
| `ux/pack`, `ux/update` | packing on the host, updating in the VM |
| `ux/give` | hands the package to the VM |
| `ux/shell` | the shell window, `shutdown`, `df` and `help` |
| `ux/upgrade` | what `update system` and `update undo` run |
| `ux/release` | publishes a release on GitHub |
| `ux/sysback` | undoes `sysupdate`, when nothing was built after it |
| `ux/menu.awk` | adds Shut Down to the menu in 9/UX's `rio` |
| `ux/session.rc`, `ux/edit` | opening files in the text editor, and the editor |
| `ux/notes` | what the agent is told about each project |
| `conv.go` | what a conversation does |
| `tools.go` | tools, and checks on what the model asks for |
| `fs.go` | turns conversations into files |
| `ninep.go` | speaks 9P |
| `model.go` | the list of models, and the fake ones |
| `deepseek.go` | the real one |
| `web.go` | search and fetch, through Tavily |
| `factotum_plan9.go` | asks factotum for the key |
| `main_plan9.go` | posts in `/srv` and mounts |

`go test -race .` runs the tests on Linux, without network or key. To include
the real DeepSeek, for well under a cent:

```sh
DEEPSEEK_KEY_FILE=~/.deepseek_api_key go test -run Real -v .
```

## Author and license

Written by [0x64616e6e](https://github.com/0x64616e6e) <daniel@este.systems>,
with the help of Claude and, for reading `AGENTS.md`, of the agent itself.
Sponsored by Este Systems.

MIT licensed; see [LICENSE](LICENSE). The libraries in `vendor` have licenses of
their own, beside their source.
