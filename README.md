# gosqlapi

Turns any SQL database into a RESTful API with auto-generated OpenAPI documentation. Currently supports MySQL, MariaDB, PostgreSQL, Oracle, Microsoft SQL Server, and SQLite.

> **Fork Notice:** This repository (`https://github.com/DO3B/gosqlapi`) is a modernized fork of [elgs/gosqlapi](https://github.com/elgs/gosqlapi).
>
> **What changed in this fork:**
> - Migrated the HTTP/HTTPS server from `net/http` to **Fiber v3** with structured `log/slog` logging, panic recovery, CORS, custom headers, and graceful shutdown.
> - Migrated configuration and CLI to **Cobra + Viper** (`JSON`, `YAML`, and `TOML` config files, `GOSQLAPI_*` environment variable overrides, CLI flags, and subcommands).
> - Added dynamic **OpenAPI 3.0.3** specification generation (`/openapi.json`, `/openapi.yaml`), embedded **Swagger UI** (`/docs`), `/healthz`, and `gosqlapi openapi`.
> - Added **OpenTelemetry** observability (OTLP traces, metrics, logs, Fiber v3 HTTP middleware, database query/pool instrumentation, and `slog` trace correlation).
> - Restructured the codebase into `cmd/` and `internal/` packages following `samber/cc-skills-golang` conventions.
> - Added **aqua**, **Task** (`Taskfile.yml`), **lefthook** (`lefthook.yml`), **golangci-lint v2**, **GoReleaser v2**, **Release Please**, **GitHub Actions** (`test`, `lint`, `security`, `release`, `release-please`), and **Dependabot**.

The intention of `gosqlapi` is not to replace a full-fledged backend server, but to provide a quick and easy way to expose SQL databases as a RESTful API without writing server code — only configuration and SQL scripts.

## Installation

### Download pre-built binaries

Pre-built static binaries (`linux`, `darwin`, `windows` for `amd64` and `arm64`) are automatically published on the [GitHub Releases](https://github.com/DO3B/gosqlapi/releases) page via GoReleaser whenever a `v*` tag is pushed.

### Build from source

```sh
$ git clone https://github.com/DO3B/gosqlapi.git
$ cd gosqlapi
$ task build
# or without Task:
$ CGO_ENABLED=0 go build ./cmd/gosqlapi
```

Or install directly with Go:

```sh
$ go install github.com/DO3B/gosqlapi/cmd/gosqlapi@latest
```

## Usage

`gosqlapi` uses **Cobra + Viper** for layered configuration resolution with the following precedence (highest to lowest):

1. **CLI flags**
2. **Environment variables** (`GOSQLAPI_*`, e.g. `GOSQLAPI_WEB_HTTP_ADDR`, `GOSQLAPI_LOG_LEVEL`, `GOSQLAPI_CACHE_TOKENS`, `GOSQLAPI_DEV_MODE`)
3. **Config file** (`JSON`, `YAML`, or `TOML`)
4. **Built-in defaults**

If `-c` / `--config` is omitted, `gosqlapi` searches for `gosqlapi.{json,yaml,yml,toml}` in `.`, `$HOME/.gosqlapi`, and `/etc/gosqlapi`:

```sh
$ gosqlapi
```

Specify a custom config file or override settings via flags or environment variables:

```sh
$ gosqlapi -c /path/to/gosqlapi.yaml --http-addr 0.0.0.0:8080 --log-level debug --log-format json
$ GOSQLAPI_WEB_HTTP_ADDR=0.0.0.0:8080 gosqlapi
```

### CLI Flags & Subcommands

| Flag | Default | Description |
| --- | --- | --- |
| `-c`, `--config` | `""` | Configuration file path (`json`, `yaml`, `toml`) |
| `--http-addr` | `""` | HTTP listen address (e.g. `127.0.0.1:8080`) |
| `--https-addr` | `""` | HTTPS listen address (requires `cert_file` and `key_file`) |
| `--log-level` | `"info"` | Log level (`debug`, `info`, `warn`, `error`) |
| `--log-format` | `"text"` | Log format (`text`, `json`) |
| `--openapi-enabled` | `true` | Expose OpenAPI spec and Swagger UI endpoints |
| `--otel-enabled` | `false` | Enable OpenTelemetry tracing, metrics, and logs |
| `--otel-endpoint` | `""` | OpenTelemetry OTLP collector endpoint |
| `--otel-protocol` | `"grpc"` | OpenTelemetry OTLP protocol (`grpc` or `http`) |
| `--otel-service-name` | `""` | OpenTelemetry `service.name` resource attribute (defaults to `OTEL_SERVICE_NAME` or `gosqlapi`) |
| `--otel-insecure` | `false` | Disable TLS for OpenTelemetry OTLP exporter |
| `-v`, `--version` | `false` | Print version and exit |

Subcommands:

```sh
# Validate configuration and SQL identifiers
$ gosqlapi validate -c gosqlapi.yaml

# Generate and print the OpenAPI 3.0.3 specification (json or yaml)
$ gosqlapi openapi -c gosqlapi.yaml --format json
$ gosqlapi openapi -c gosqlapi.yaml --format yaml

# Print build version, commit, and build date
$ gosqlapi version
```

### OpenAPI Specification & Swagger UI

When `web.openapi.enabled` is `true` (the default), `gosqlapi` dynamically generates and serves an OpenAPI 3.0.3 specification for all configured databases, tables, and SQL scripts:

- `GET /openapi.json` — OpenAPI 3.0.3 JSON specification
- `GET /openapi.yaml` — OpenAPI 3.0.3 YAML specification
- `GET /docs` — Embedded Swagger UI
- `GET /oauth2-redirect.html` — Swagger UI OAuth2 redirect handler (served alongside `docs_path`)
- `GET /healthz` — Service health check endpoint

How the OpenAPI generator discovers your API:

- **Tables**: Generates collection (`GET`, `POST`) and item (`GET`, `PUT`, `DELETE`) operations, `.page_size`/`.offset`/`.order_by`/`.show_total` parameters, and performs best-effort live column type introspection (`SELECT * FROM <table> WHERE 1=0`) to populate property schemas and query filter parameters.
- **Scripts**: Parses SQL scripts to extract user `?param?` inputs (ignoring internal `!metadata!` parameters) and `-- @label:` exported response properties. Exposes `PATCH /{db}/{script}` and, when no table shares the same object name, `GET /{db}/{script}`.
- **Security**: Includes the built-in `bearerAuth` HTTP bearer scheme by default and supports custom OpenAPI 3.0.3 schemes under `web.openapi.security_schemes` (`oauth2` with `authorization_code`/`implicit`/`password`/`client_credentials` flows, `apiKey`, `http`, `openIdConnect`, accepting either `snake_case` or OpenAPI `camelCase` keys). Configured schemes are kept alongside `bearerAuth` (or override it if named `bearerAuth`) and automatically attached as OR alternatives to private endpoints unless overridden by `web.openapi.security`. Database URLs, credentials, raw SQL, and configured tokens are omitted from the generated spec.

Full `web` and `log` configuration example (YAML):

```yaml
web:
  http_addr: "127.0.0.1:8080"
  cors: true
  read_timeout: 30s
  write_timeout: 30s
  idle_timeout: 120s
  body_limit: 10485760
  openapi:
    enabled: true
    title: "gosqlapi"
    description: "Auto-generated REST API from SQL databases"
    spec_path: "/openapi.json"
    yaml_path: "/openapi.yaml"
    docs_path: "/docs"
    server_url: ""
    security_schemes:
      oauth2Auth:
        type: "oauth2"
        description: "OAuth2 Authorization Code flow"
        flows:
          authorization_code:
            authorization_url: "https://auth.example.com/oauth/authorize"
            token_url: "https://auth.example.com/oauth/token"
            refresh_url: "https://auth.example.com/oauth/refresh"
            scopes:
              "read:data": "Read records"
              "write:data": "Write records"
    # Optional override for private operation security requirements:
    # security:
    #   - bearerAuth: []
    #   - oauth2Auth: ["read:data"]
log:
  level: "info"
  format: "text"
```

### OpenTelemetry

`gosqlapi` supports OpenTelemetry **traces**, **metrics**, and **logs** over OTLP (`grpc` or `http`/`http/protobuf`), disabled by default (`otel.enabled: false`).

When enabled, it exports:
- **Traces**: W3C `traceparent` / `baggage` propagation, Fiber v3 HTTP server spans, authorization spans (`auth.authorize`), parameterized SQL client spans (`SELECT`, `INSERT`, `UPDATE`, `DELETE`, `TRANSACTION`), and OpenAPI generation spans (`openapi.generate`). Sensitive tokens, database URLs, and raw parameter values are never recorded on spans.
- **Metrics**: HTTP server metrics (`http.server.request.duration`, `http.server.request.body.size`, `http.server.response.body.size`, `http.server.active_requests`), SQL client metrics (`db.client.operation.duration`, `db.client.connection.count`), and Go runtime metrics (`go.memory.*`, `go.goroutine.count`, etc.).
- **Logs & Trace Correlation**: Standard `slog` records automatically include `trace_id` and `span_id` when emitted within an active trace, and are bridged to OTLP logs via `otelslog` when `otel.logs_enabled` is `true`.

Configuration example (YAML) and environment overrides (`GOSQLAPI_OTEL_*` or standard `OTEL_*`):

```yaml
otel:
  enabled: true
  service_name: "gosqlapi"      # or OTEL_SERVICE_NAME / GOSQLAPI_OTEL_SERVICE_NAME
  protocol: "grpc"              # "grpc" or "http" (also accepts "http/protobuf")
  endpoint: "127.0.0.1:4317"    # optional; defaults to OTEL_EXPORTER_OTLP_ENDPOINT
  insecure: true                # disable TLS for local/collector endpoints
  headers: {}                   # optional OTLP headers (e.g. authorization)
  sample_ratio: 1.0             # 0.0..1.0 with ParentBased(TraceIDRatioBased)
  traces_enabled: true
  metrics_enabled: true
  logs_enabled: true
  trace_header: "X-Trace-Id"    # optional response header exposing active trace ID
```

```sh
$ GOSQLAPI_OTEL_ENABLED=true GOSQLAPI_OTEL_ENDPOINT=http://localhost:4318 GOSQLAPI_OTEL_PROTOCOL=http gosqlapi
# or via CLI flags:
$ gosqlapi --otel-enabled --otel-protocol grpc --otel-endpoint 127.0.0.1:4317 --otel-insecure
```

#### Testing with Docker Compose (MySQL + Grafana OTel LGTM)

A ready-to-run [docker-compose.yml](docker-compose.yml) and [tests/otel-mysql.yaml](tests/otel-mysql.yaml) stack starts **MySQL 8.4**, **Grafana OTel LGTM** (`grafana/otel-lgtm`), and **gosqlapi**:

```sh
$ docker compose up --build
```

Once all services report healthy, exercise the API to generate traces, metrics, and correlated logs:

```sh
# Initialize MySQL tables and seed sample data + managed tokens
$ curl -X PATCH http://localhost:8080/test_db/init \
  -H 'Content-Type: application/json' \
  -d '{"low": 0, "high": 3}'

# Table CRUD (public_read / public_write)
$ curl -X GET http://localhost:8080/test_db/test_table
$ curl -X POST http://localhost:8080/test_db/test_table \
  -H 'Content-Type: application/json' \
  -d '{"id": 4, "name": "Delta"}'

# Authenticated table query (managed token)
$ curl -X GET http://localhost:8080/test_db/token_table \
  -H 'Authorization: Bearer super'

# Trigger live MySQL OpenAPI introspection
$ curl -X GET http://localhost:8080/openapi.json
```

Open Grafana at `http://localhost:3000` (credentials `admin` / `admin`) and explore **Tempo** (traces), **Prometheus/Mimir** (HTTP, DB, and Go runtime metrics), and **Loki** (logs linked by `trace_id`).

## Change Log

### Fork v2 (Fiber v3 + Viper + OpenAPI)

- Migrated HTTP server to **Fiber v3** with structured `log/slog` request logging, panic recovery, CORS, custom headers, `/healthz`, and graceful shutdown.
- Migrated configuration and CLI to **Cobra + Viper** (`JSON`/`YAML`/`TOML` config files, `GOSQLAPI_*` env vars, CLI flag overrides, `validate`/`openapi`/`version` subcommands).
- Added dynamic **OpenAPI 3.0.3** spec generation (`/openapi.json`, `/openapi.yaml`, `/docs`, and `gosqlapi openapi`) with best-effort live table schema introspection and SQL script parameter/label extraction.
- Reorganized codebase into `cmd/gosqlapi/` and `internal/` packages following `samber/cc-skills-golang` conventions.
- Added `aqua.yaml`, `Taskfile.yml`, `lefthook.yml`, `.golangci.yml`, `.goreleaser.yml`, `.github/dependabot.yml`, and GitHub Actions (`test`, `lint`, `security`, `release`).

### Upstream Version 43

Previously HTTP PATCH method was used to execute pre-defined SQL queries. Now
HTTP GET method can be used to execute pre-defined SQL queries, if the script
name does not conflict with the table name. The HTTP PATCH method is still
supported. The reason for this change is to allow caching of the pre-defined SQL
queries. So use HTTP GET method to execute pre-defined SQL queries if you want
to cache the results.

## Hello World

### On the server side

Prepare `gosqlapi.json` and `init.sql` in the current directory, and run
`gosqlapi`:

`gosqlapi.json`:

```json
{
  "web": {
    "http_addr": "127.0.0.1:8080",
    "cors": true
  },
  "databases": {
    "test_db": {
      "type": "sqlite",
      "url": ":memory:"
    }
  },
  "scripts": {
    "init": {
      "database": "test_db",
      "path": "init.sql",
      "public_exec": true
    }
  },
  "tables": {
    "test_table": {
      "database": "test_db",
      "name": "TEST_TABLE",
      "public_read": true,
      "public_write": true
    }
  }
}
```

`init.sql`:

```sql
drop TABLE IF EXISTS TEST_TABLE;
create TABLE IF NOT EXISTS TEST_TABLE(
    ID INTEGER NOT NULL PRIMARY KEY,
    NAME VARCHAR(50)
);

insert INTO TEST_TABLE (ID, NAME) VALUES (1, 'Alpha');
insert INTO TEST_TABLE (ID, NAME) VALUES (2, 'Beta');
insert INTO TEST_TABLE (ID, NAME) VALUES (3, 'Gamma');

-- @label: data
SELECT * FROM TEST_TABLE WHERE ID > ?low? AND ID < ?high?;
```

### On the client side

#### Run a pre-defined SQL query

```sh
$ curl -X PATCH 'http://localhost:8080/test_db/init/' \
  --header 'Content-Type: application/json' \
  --data-raw '{
  "low": 0,
  "high": 3
}'
```

```json
{
  "data": [
    { "id": 1, "name": "Alpha" },
    { "id": 2, "name": "Beta" }
  ]
}
```

#### Get a record

```sh
$ curl -X GET 'http://localhost:8080/test_db/test_table/1'
```

```json
{ "id": 1, "name": "Alpha" }
```

#### Create a new record

```sh
$ curl -X POST 'http://localhost:8080/test_db/test_table' \
  --header 'Content-Type: application/json' \
  --data-raw '{
  "id": 4,
  "name": "Delta"
}'
```

```json
{ "last_insert_id": 4, "rows_affected": 1 }
```

#### Update a record

```sh
$ curl -X PUT 'http://localhost:8080/test_db/test_table/4' \
  --header 'Content-Type: application/json' \
  --data-raw '{
  "name": "Omega"
}'
```

```json
{ "last_insert_id": 4, "rows_affected": 1 }
```

#### Delete a record

```sh
$ curl -X DELETE 'http://localhost:8080/test_db/test_table/4'
```

```json
{ "last_insert_id": 4, "rows_affected": 1 }
```

#### Primary Key

If the table's primary key is not `ID`, you can specify the primary key for a
table in the `gosqlapi.json` file:

```json
{
  "tables": {
    "test_table": {
      "database": "test_db",
      "name": "TEST_TABLE",
      "primary_key": "UID"
    }
  }
}
```

#### Search for records

```sh
$ curl -X GET 'http://localhost:8080/test_db/test_table?name=Beta'
```

```json
[{ "id": 2, "name": "Beta" }]
```

#### Search for records with .page_size, .offset and .order_by

```sh
$ curl --request GET \
  --url 'http://localhost:8080/test_db/test_table?.page_size=2&.offset=1&.show_total=1'
```

```json
{
  "data": [
    {
      "id": 2,
      "name": "Beta"
    },
    {
      "id": 3,
      "name": "Gamma"
    }
  ],
  "offset": 1,
  "page_size": 2,
  "total": 3
}
```

You can use the following parameters:

- `.page_size`: maximum number of records returned
- `.offset`: offset the number of records returned
- `.order_by`: order the records returned
- `.show_total`: show the total number of records

You can give a table a default `page_size`, `order_by`, `show_total` and
`exported_columns` by setting them in `gosqlapi.json`:

```json
{
  "tables": {
    "test_table": {
      "database": "test_db",
      "name": "TEST_TABLE",
      "public_read": true,
      "public_write": true,
      "page_size": 10,
      "order_by": "NAME DESC, ID ASC",
      "show_total": true,
      "exported_columns": ["ID", "NAME AS USERNAME"]
    }
  }
}
```

If `exported_columns` is not set or is empty, all columns will be exported.

### Passing SQL `NULL` from URL parameters

You can pass SQL `NULL` from URL parameters by setting `null_value` in
`gosqlapi.json`. For example:

```json
{
  "null_value": "null"
}
```

Then you can pass `null` from URL parameters:

```sh
$ curl -X GET 'http://localhost:8080/test_db/test_table?name=null'
```

```json
[{ "id": 1, "name": null }]
```

## Access Control

When a script has `public_exec` set to true, it can be executed by public users.
When a table has `public_read` set to true, it can be read by public users. When
a table has `public_write` set to true, it can be written by public users.

When a script or table is set to not be accessible by public users, an auth
token is required to access the script or table. The client should send the auth
token back to the server in the `Authorization` header (either `Bearer <token>` or raw `<token>`).
The server verifies the token using constant-time comparison for static tokens and returns
`401 Unauthorized` if access is denied.

### Simple Tokens

Simple tokens are configured in `gosqlapi.json` (or YAML/TOML):

> **Note:** Viper lowercases map keys when loading configuration files. Always use lowercase (such as hex digests) for static token keys in `tokens`. Managed tokens stored in a SQL database preserve exact casing.

```json
{
  "tokens": {
    "401d2fe0a18b26b4ce5f16c76cca6d484707f70a3a804d1c2f5e3fa1971d2fc0": [
      {
        "target_database": "test_db",
        "target_objects": ["test_table"],
        "read_private": true,
        "write_private": true,
        "allowed_origins": ["localhost", "*.example.com"]
      },
      {
        "target_database": "test_db",
        "target_objects": ["init"],
        "exec_private": true
      }
    ]
  }
}
```

In the example above, the auth token is configured to allow users to read and
write `test_table` and execute `init` script in `test_db`.

The `allowed_origins` field is optional. If it is set, the server will only
allow requests from the specified origins. It checks the `Origin` or `Referer`
header to determine the origin of the request. If it is not set, it will reject
all requests. If it is set to `*`, it will allow requests from all origins or
referers.

You can use `*` to match all databases or all target objects:

```json
{
  "tokens": {
    "401d2fe0a18b26b4ce5f16c76cca6d484707f70a3a804d1c2f5e3fa1971d2fc0": [
      {
        "target_database": "*",
        "target_objects": ["*"],
        "read_private": true,
        "write_private": true,
        "exec_private": true,
        "allowed_origins": ["*"]
      }
    ]
  }
}
```

### Managed Tokens

#### Token Table

Managed tokens are stored in the database. The table and database that will
store managed tokens are configured as `managed_tokens` in `gosqlapi.json`:

```json
{
  "managed_tokens": {
    "database": "test_db",
    "table_name": "TOKENS"
  }
}
```

The table that stores managed tokens should have the following schema:

```sql
CREATE TABLE IF NOT EXISTS `TOKENS` (
  `ID` CHAR(36) NOT NULL,
  `USER_ID` CHAR(36) NOT NULL,
  `TOKEN` VARCHAR(255) NOT NULL,              -- required, auth token
  `TARGET_DATABASE` VARCHAR(255) NOT NULL,    -- required, target database
  `TARGET_OBJECTS` TEXT NOT NULL,             -- required, target objects, separated by whitespace
  `READ_PRIVATE` INT NOT NULL DEFAULT 0,      -- required, 1: read, 0: no read
  `WRITE_PRIVATE` INT NOT NULL DEFAULT 0,     -- required, 1: write, 0: no write
  `EXEC_PRIVATE` INT NOT NULL DEFAULT 0,      -- required, 1: exec, 0: no exec
  `ALLOWED_ORIGINS` TEXT NOT NULL,            -- required, allowed origins or referers, separated by whitespace
  CONSTRAINT `PRIMARY` PRIMARY KEY (`ID`)
);
CREATE INDEX TOKEN_INDEX ON TOKENS (TOKEN);
```

When `managed_tokens` is configured, static `tokens` in the config file are ignored.

If you already have a table that stores managed tokens, you can map the fields
in that token table as follows:

```json
{
  "managed_tokens": {
    "database": "test_db",
    "table_name": "TOKENS",
    "token": "AUTH_TOKEN",
    "target_database": "TARGET_DATABASE",
    "target_objects": "TARGET_OBJECTS",
    "read_private": "READ_PRIVATE",
    "write_private": "WRITE_PRIVATE",
    "exec_private": "EXEC_PRIVATE",
    "allowed_origins": "ALLOWED_ORIGINS"
  }
}
```

#### Token Query

Instead of specifying `table_name`, you can use a `query` in the config. The
`query` should return the same columns as the token table:

```json
{
  "managed_tokens": {
    "database": "test_db",
    "query": "SELECT TARGET_DATABASE AS target_database, TARGET_OBJECTS AS target_objects, READ_PRIVATE AS read_private, WRITE_PRIVATE AS write_private, EXEC_PRIVATE AS exec_private, ALLOWED_ORIGINS AS allowed_origins FROM TOKENS WHERE TOKEN=?token?"
  }
}
```

If the query is long, you can store it in a separate file:

```json
{
  "managed_tokens": {
    "database": "test_db",
    "query_path": "token_query.sql"
  }
}
```

#### Cache Managed Tokens

In production, you may want to cache managed tokens in memory. To enable
caching, set `cache_tokens` to `true` (or `GOSQLAPI_CACHE_TOKENS=true`):

```json
{
  "cache_tokens": true
}
```

When a token is updated, clear its cache entry by sending a `POST` request to `/.clear-tokens` with:

```
Authorization: Bearer <auth token>
```

## Pre-defined SQL Queries

There are a few things to note when defining a pre-defined SQL query in a script:

```sql
drop TABLE IF EXISTS TEST_TABLE;
create TABLE IF NOT EXISTS TEST_TABLE(
    ID INTEGER NOT NULL PRIMARY KEY,
    NAME TEXT
);

insert INTO TEST_TABLE (ID, NAME) VALUES (1, 'Alpha');
insert INTO TEST_TABLE (ID, NAME) VALUES (2, 'Beta');
insert INTO TEST_TABLE (ID, NAME) VALUES (3, 'Gamma');

-- @label: data
SELECT * FROM TEST_TABLE WHERE ID > ?low? AND ID < ?high?;
```

1. You can define multiple SQL statements in a single script, separated by `;`. All statements execute inside a single transaction — if any fails, the transaction rolls back.
2. Statements starting with an **uppercase** letter export their results to the JSON response; statements starting with a **lowercase** letter do not.
3. Label a statement with `-- @label: label_name` to set its key in the returned JSON object.
4. Use `?param_name?` to bind parameters from JSON body fields or query parameters.

### Inline scripts

You can define a script inline in the config file:

```json
{
  "scripts": {
    "init": {
      "database": "test_db",
      "sql": "drop TABLE IF EXISTS TEST_TABLE; create TABLE IF NOT EXISTS TEST_TABLE( ID INTEGER NOT NULL PRIMARY KEY, NAME TEXT ); insert INTO TEST_TABLE (ID, NAME) VALUES (1, 'Alpha'); -- @label: data \n SELECT * FROM TEST_TABLE WHERE ID > ?low? AND ID < ?high?;"
    }
  }
}
```

When both `sql` and `path` are defined, `path` takes precedence.

### Edit scripts in dev mode

When running in dev mode (`"dev_mode": true`, `GOSQLAPI_DEV_MODE=true`, or legacy `env=dev`), `gosqlapi` reloads file-backed (`path`) scripts on every request without restarting:

```sh
$ GOSQLAPI_DEV_MODE=true gosqlapi
```

Do not use dev mode in production, as it reads script files from disk on every request.

## Request Metadata in Pre-defined SQL Queries

You can bind request metadata in pre-defined SQL queries using `!name!` markers (case-insensitive, bound as SQL parameters just like `?name?`):

```sql
SELECT
!remote_addr! as "REMOTE_ADDRESS",
!host! as "HOST",
!method! as "METHOD",
!path! as "PATH",
!query! as "QUERY",
!user_agent! as "USER_AGENT",
!referer! as "REFERER",
!accept! as "ACCEPT",
!AUThorization! as "AUTHORIZATION";
```

## Database Configuration

### SQLite (pure-Go `modernc.org/sqlite`, no CGO required)

```json
{
  "databases": {
    "test_db": {
      "type": "sqlite",
      "url": "./test_db.sqlite3"
    }
  }
}
```

### MySQL and MariaDB

```json
{
  "databases": {
    "test_db": {
      "type": "mysql",
      "url": "user:pass@tcp(localhost:3306)/test_db"
    }
  }
}
```

### PostgreSQL (`pq` or `pgx`)

```json
{
  "databases": {
    "test_db": {
      "type": "pq",
      "url": "postgres://user:pass@localhost:5432/test_db?sslmode=disable"
    }
  }
}
```

```json
{
  "databases": {
    "test_db": {
      "type": "pgx",
      "url": "postgres://user:pass@localhost:5432/test_db"
    }
  }
}
```

### Microsoft SQL Server

```json
{
  "databases": {
    "test_db": {
      "type": "sqlserver",
      "url": "sqlserver://user:pass@localhost:1433?database=test_db"
    }
  }
}
```

### Oracle

```json
{
  "databases": {
    "test_db": {
      "type": "oracle",
      "url": "oracle://user:pass@localhost:1521/test_db"
    }
  }
}
```

### Oracle Cloud TLS

```json
{
  "databases": {
    "test_db": {
      "type": "oracle",
      "url": "oracle://user:pass@:0/?SSL VERIFY=FALSE&connStr=(description=(retry_count=20)(retry_delay=3)(address=(protocol=tcps)(port=1521)(host=host))(connect_data=(service_name=service_name))(security=(ssl_server_dn_match=yes)))"
    }
  }
}
```

### Store passwords in environment variables

Reference environment variables in `type` or `url` with the `env:` prefix:

```json
{
  "databases": {
    "test_db": {
      "type": "env:db_type",
      "url": "env:db_url"
    }
  }
}
```

```sh
$ db_type=sqlite db_url=./test_db.sqlite3 gosqlapi
```

## HTTPS

```json
{
  "web": {
    "http_addr": "127.0.0.1:8080",
    "https_addr": "127.0.0.1:8443",
    "cert_file": "/path/to/cert.pem",
    "key_file": "/path/to/key.pem",
    "cors": true
  }
}
```

## Custom HTTP Headers

```json
{
  "web": {
    "http_addr": "127.0.0.1:8080",
    "cors": false,
    "http_headers": {
      "Access-Control-Allow-Origin": "https://example.com"
    }
  }
}
```

## Project Layout & Development

```text
.
├── cmd/gosqlapi/           # Minimal Cobra CLI entrypoint
├── internal/
│   ├── auth/               # Static & managed token authorization
│   ├── config/             # Viper configuration loading & validation
│   ├── database/           # SQL connection manager, CRUD, script exec, introspection
│   ├── drivers/            # database/sql driver registrations
│   ├── openapi/            # OpenAPI 3.0.3 generator & embedded Swagger UI
│   ├── server/             # Fiber v3 HTTP/HTTPS server, middleware & handlers
│   └── telemetry/          # OpenTelemetry setup, OTLP exporters, and slog trace correlation
├── scripts/                # Sample SQL scripts
├── tests/                  # Integration database configs
├── test-dockers/           # Dockerfiles for integration database testing
├── .github/
│   ├── codeql/             # CodeQL security-and-quality config
│   ├── workflows/          # test.yml, lint.yml, security.yml, release.yml, release-please.yml
│   └── dependabot.yml      # Weekly Go module & GitHub Actions updates
├── .golangci.yml           # golangci-lint v2 configuration
├── .goreleaser.yml         # GoReleaser v2 multi-platform build & release config
├── .release-please-manifest.json
├── aqua.yaml               # Pinned dev toolchain (task, golangci-lint, goreleaser, lefthook, govulncheck)
├── lefthook.yml            # Git pre-commit & pre-push hooks
├── release-please-config.json
└── Taskfile.yml            # Task runner recipes
```

### Toolchain & Task Runner

Development tools are pinned in [aqua.yaml](aqua.yaml) and orchestrated via [Taskfile.yml](Taskfile.yml) and [lefthook.yml](lefthook.yml):

```sh
# Install pinned CLI tools via aqua
$ aqua install

# Install git hooks (pre-commit: format, vet, lint; pre-push: test, mod-tidy)
$ task hooks:install

# Run common development tasks
$ task fmt             # golangci-lint fmt + go vet
$ task lint            # golangci-lint run
$ task test            # go test -v -shuffle=on -count=1 -coverprofile=coverage.out ./...
$ task test:race       # go test with -race
$ task test:integration # integration tests (-tags=integration)
$ task audit           # govulncheck ./...
$ task check           # vet + lint + test + audit
$ task build           # build static binary to bin/gosqlapi
$ task release:check   # validate .goreleaser.yml
$ task all             # clean + lint + test + build
```

### CI/CD & Automated Releases

- **Tests** (`.github/workflows/test.yml`): Runs `go mod verify`, `go mod tidy` diff check, `go build`, and `go test -v -race -shuffle=on` across Go `1.27` and `stable`.
- **Lint** (`.github/workflows/lint.yml`): Runs `go vet` and `golangci-lint` v2.
- **Security** (`.github/workflows/security.yml`): Runs `govulncheck`, `gosec` (SARIF), and `CodeQL` on pushes, PRs, and weekly schedule.
- **Release Please** (`.github/workflows/release-please.yml`): Runs after `Tests`, `Lint`, and `Security` complete on `main`/`master`, opening/updating release PRs, `CHANGELOG.md`, and `.release-please-manifest.json` from conventional commits, then triggering `release.yml` when a release is created.
- **Releases** (`.github/workflows/release.yml`): On `v*` tag pushes or `workflow_call` from Release Please, runs tests and attaches multi-platform archives + `checksums.txt` to the GitHub Release via GoReleaser (`mode: keep-existing`).
- **Dependabot** (`.github/dependabot.yml`): Opens weekly grouped PRs for Go modules and GitHub Actions.

## Auto start with systemd

Create service unit file `/etc/systemd/system/gosqlapi.service` with the following content:

```ini
[Unit]
After=network.target

[Service]
WorkingDirectory=/home/user/gosqlapi/
ExecStart=/usr/local/bin/gosqlapi -c /home/user/gosqlapi/gosqlapi.yaml

[Install]
WantedBy=default.target
```

```sh
$ sudo systemctl enable gosqlapi
$ sudo systemctl start gosqlapi
$ sudo systemctl status gosqlapi
```

## License

MIT License

Copyright (c) 2024 Qian Chen

Permission is hereby granted, free of charge, to any person obtaining a copy of
this software and associated documentation files (the "Software"), to deal in
the Software without restriction, including without limitation the rights to
use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of
the Software, and to permit persons to whom the Software is furnished to do so,
subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS
FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR
COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER
IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN
CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.
