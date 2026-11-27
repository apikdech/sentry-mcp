A read-only, env-aware Sentry MCP server. It is not Sentry's official `getsentry/sentry-mcp`.

Every call names an env. An env file fixes the Sentry instance and the exact (project, environment) pairs that env may read. The server has three tools: `issues` (list issues), `issue` (one issue with its latest event) and `trace` (a trace summary). User data, cookies and headers are removed from events.

## Install

Download the archive for your system and `SHA256SUMS` from the latest release. Archives are named `sentry-mcp_<version>_<os>_<arch>.tar.gz` (`linux` or `darwin`; `amd64` or `arm64`).

```sh
sha256sum -c --ignore-missing SHA256SUMS         # Linux
shasum -a 256 -c --ignore-missing SHA256SUMS     # macOS
tar -xzf sentry-mcp_<version>_<os>_<arch>.tar.gz
```

## Use with stdio

For a local MCP client such as Claude Code, run:

```sh
sentry-mcp --stdio --config config.yaml --secrets ~/.sentry-mcp.env
```

`--secrets` names a file of `KEY=VALUE` lines (blank lines are skipped, and so is a line that starts with `#`: only whole-line comments are allowed. A `#` after a value is part of the value. A leading `export ` and one pair of quotes are allowed). The file must be `chmod 600`, or the load fails. A variable already set in your shell wins over the file.

In stdio mode the config is lenient: `listen` is not needed, and an instance without a token is turned off with a warning on stderr. The envs that use it are dropped.

## Use over HTTP

Without `--stdio`, the server listens on `listen` and serves `/mcp`. A client must send `Authorization: Bearer <token>`. The token is read from the variable named by `token_env` (default `SENTRY_MCP_TOKEN`) and must have at least 32 characters. `GET /healthz` needs no token. `sentry-mcp health [--url URL]` calls it (default `http://127.0.0.1:8093/healthz`) and exits 1 on failure.

## Check

```sh
sentry-mcp check --config config.yaml --secrets ~/.sentry-mcp.env
```

It asks each instance for the project IDs it needs, and prints one line per instance:

```
ok   sentry-example
fail sentry-example-prod: <reason>
off  other-instance: no credentials
```

`off` means the token variable is unset. The command exits 1 if any line is `fail`. No line shows a token.

## Config reference

See `config.example.yaml`. The default config path is `/etc/sentry-mcp/config.yaml`. Unknown keys are an error.

| Key | Meaning |
| --- | --- |
| `listen` | HTTP address. Required, except with `--stdio`. |
| `token_env` | Variable that holds the bearer token for HTTP clients. Default `SENTRY_MCP_TOKEN`. |
| `envs_file` | Path of the env file. Required. |
| `instances.<name>.url` | Sentry URL. Must be `https`. |
| `instances.<name>.org` | Sentry organization slug. |
| `instances.<name>.token_env` | Variable that holds the Sentry API token. Tokens are never read from the file. Use a read-only token. |
| `limits.max_issues` | Issues per answer. Default 10. |
| `limits.max_frames` | Stack frames per exception. Default 12. |
| `limits.max_spans` | Spans per trace summary. Default 10. |
| `limits.max_value_chars` | Characters per value. Default 600. |
| `limits.max_result_bytes` | Size of one answer. Default 60000. |
| `limits.timeout` | Timeout of one Sentry request. Default `20s`. |
| `limits.max_window` | Longest time window a call may ask for. Default `336h` (14 days). |

## Env file reference

The env file can be shared with other tools (see `examples/envs.yaml` for a full file). The loader is strict: unknown keys are an error, and every env must pass the same checks as in the other tools, so a file with only `sentry` blocks does not load. This is the smallest file that loads:

```yaml
defaults:
  repo: app                         # repo of each env's services
repos:
  app: {}                           # every repo that an env uses
envs:
  staging:
    index: "logs-*"                 # log index of the env
    namespace: app-staging          # unique per env
    sentry:
      instance: sentry-example      # a key of instances in the config
      projects:                     # Sentry project slug: Sentry environment
        my-backend: staging
        my-ui: staging
```

Required keys:

- `envs`: at least one env.
- `envs.<name>.index` and `envs.<name>.namespace`. A namespace can belong to only one env.
- `defaults.repo` (or a `repo` on each `health` entry), and a `repos` entry for each repo that is used. An env without `health` still uses `defaults.repo`.
- In a `sentry` block: `instance` and at least one project with a non-empty Sentry environment. One (instance, project, environment) can belong to only one env.

This server uses only the `sentry` block of each env; it checks the other keys but does not use them. An env without a `sentry` block has no Sentry. An `instance` that is not in the config is an error. Without `--stdio`, at least one env must have a `sentry` block.

## License

MIT.
