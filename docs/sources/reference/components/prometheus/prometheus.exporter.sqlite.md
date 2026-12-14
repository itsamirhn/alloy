---
canonical: https://grafana.com/docs/alloy/latest/reference/components/prometheus/prometheus.exporter.sqlite/
aliases:
  - ../prometheus.exporter.sqlite/ # /docs/alloy/latest/reference/components/prometheus.exporter.sqlite/
description: Learn about prometheus.exporter.sqlite
labels:
  stage: experimental
  products:
    - oss
title: prometheus.exporter.sqlite
---

# `prometheus.exporter.sqlite`

{{< docs/shared lookup="stability/experimental.md" source="alloy" version="<ALLOY_VERSION>" >}}

The `prometheus.exporter.sqlite` component runs SQL queries against a local SQLite database file and exposes the results as Prometheus metrics.
It embeds [`sql_exporter`][sql-exporter] and uses the same collector configuration format as [`prometheus.exporter.mssql`][mssql].

The component opens the database file read-only, so it never changes your data and never creates a missing file.

You can specify multiple `prometheus.exporter.sqlite` components by giving them different labels.

[sql-exporter]: https://github.com/burningalchemist/sql_exporter
[mssql]: ../prometheus.exporter.mssql/

## Usage

```alloy
prometheus.exporter.sqlite "<LABEL>" {
  path         = "<DATABASE_PATH>"
  query_config = "<QUERY_CONFIG>"
}
```

## Arguments

You can use the following arguments with `prometheus.exporter.sqlite`:

| Name           | Type       | Description                                                  | Default | Required |
| -------------- | ---------- | ------------------------------------------------------------ | ------- | -------- |
| `path`         | `string`   | Path to the SQLite database file.                            |         | yes      |
| `query_config` | `string`   | Collector configuration that maps SQL queries to metrics.    |         | yes      |
| `timeout`      | `duration` | Total time for one scrape, including waiting for database locks. | `"10s"` | no       |

`path` can be absolute or relative to the working directory of {{< param "PRODUCT_NAME" >}}.
The file must already exist.
`timeout` must be positive.

`query_config` must be a YAML string.
{{< param "PRODUCT_NAME" >}} parses it strictly and rejects unknown fields.
Refer to [`sql_exporter`][sql-exporter-collectors] for details on how to write a collector configuration.
You can also load it from the exports of another component, for example `local.file.<LABEL>.content`.

The component sets the `instance` label on its exported targets to the absolute path of the database file.

The component opens the database with `mode=ro` and a busy timeout equal to `timeout`, and opens a new connection for each scrape, so it always reads the current file.
`timeout` is the total time for all queries in one scrape.
If a query doesn't finish in that time, for example because another process holds a lock on the database, the component drops the metrics from the queries that didn't finish and logs the error.

The component never writes to your data.
For a database that uses [write-ahead logging][wal], readers aren't blocked by writers, but SQLite needs the `-wal` and `-shm` files next to the database.
If they don't exist, SQLite creates them, so the user that runs {{< param "PRODUCT_NAME" >}} needs write access to the directory of the database file.

[sql-exporter-collectors]: https://github.com/burningalchemist/sql_exporter#collectors
[wal]: https://www.sqlite.org/wal.html

## Blocks

The `prometheus.exporter.sqlite` component doesn't support any blocks. You can configure this component with arguments.

## Exported fields

{{< docs/shared lookup="reference/components/exporter-component-exports.md" source="alloy" version="<ALLOY_VERSION>" >}}

## Component health

`prometheus.exporter.sqlite` is only reported as unhealthy if given an invalid configuration.
In those cases, exported fields retain their last healthy values.

## Debug information

`prometheus.exporter.sqlite` doesn't expose any component-specific debug information.

## Debug metrics

`prometheus.exporter.sqlite` doesn't expose any component-specific debug metrics.

## Example

The following example counts the rows of a `jobs` table by status, and uses a [`prometheus.scrape`][scrape] component to collect the metrics:

```alloy
prometheus.exporter.sqlite "app" {
  path         = "/var/lib/myapp/app.db"
  timeout      = "2s"
  query_config = `
    collector_name: app
    metrics:
      - metric_name: app_jobs
        type: gauge
        help: Jobs by status.
        key_labels: [status]
        values: [value]
        query: SELECT status, count(*) AS value FROM jobs GROUP BY status
  `
}

prometheus.scrape "demo" {
  targets    = prometheus.exporter.sqlite.app.targets
  forward_to = [prometheus.remote_write.demo.receiver]
}

prometheus.remote_write "demo" {
  endpoint {
    url = "<PROMETHEUS_REMOTE_WRITE_URL>"

    basic_auth {
      username = "<USERNAME>"
      password = "<PASSWORD>"
    }
  }
}
```

Replace the following:

- _`<PROMETHEUS_REMOTE_WRITE_URL>`_: The URL of the Prometheus `remote_write` compatible server to send metrics to.
- _`<USERNAME>`_: The username to use for authentication to the `remote_write` API.
- _`<PASSWORD>`_: The password to use for authentication to the `remote_write` API.

[scrape]: ../prometheus.scrape/
<!-- START GENERATED COMPATIBLE COMPONENTS -->

## Compatible components

`prometheus.exporter.sqlite` has exports that can be consumed by the following components:

- Components that consume [Targets](../../../compatibility/#targets-consumers)

{{< admonition type="note" >}}
Connecting some components may not be sensible or components may require further configuration to make the connection work correctly.
Refer to the linked documentation for more details.
{{< /admonition >}}

<!-- END GENERATED COMPATIBLE COMPONENTS -->