#!/usr/bin/env bash
# Requires Helm and mikefarah/yq v4. No cluster access needed.
set -euo pipefail

chart="$(dirname "$0")/../chart"
es=ebpfFlowEventCollector.elasticsearch
render() {
  helm template demo "$chart" --namespace test --set switchSubscription.mtls.mode=disabled "$@"
}
check() {
  yq ea -e "$1" - <<<"$manifest" >/dev/null || {
    printf 'Failed assertion: %s\n' "$1" >&2
    exit 1
  }
}
external=(--set "$es.enabled=true" --set "$es.endpoints[0]=https://es:9200" --set "$es.existingSecret=writer")
sflow=(--set sflow.enabled=true "${external[@]}" --set "$es.tls.caSecretName=ca" --set "$es.tls.caSecretKey=chain.pem")
manifest=$(render "${sflow[@]}" --set "$es.schema.user=setup" --set "$es.schema.existingSecret=bootstrap" --set "$es.schema.existingSecretKey=elastic")
check 'select(.kind == "Job") | .metadata.annotations."helm.sh/hook" == "pre-install,pre-upgrade"'
check 'select(.kind == "Job") | .spec.template.spec.containers[0].env[] | select(.name == "ES_PASSWORD") | .valueFrom.secretKeyRef | (.name == "bootstrap" and .key == "elastic")'
check 'select(.kind == "Job") | .spec.template.spec.containers[0].env[] | select(.name == "ES_SCHEMA_CONFIG") | .value | from_json | (.sflow.index == "unifabric-switch-sflow" and .rdma == null)'
check 'select(.kind == "ConfigMap" and .data."config.yaml" != null) | .data."config.yaml" | from_yaml | (.exporters."elasticsearch/sflow".tls.ca_file == "/etc/elasticsearch-ca/ca.crt" and .exporters.elasticsearch == null)'
check 'select(.kind == "GrafanaDatasource" and .spec.datasource.uid == "unifabric-sflow-elasticsearch") | .spec.datasource.secureJsonData.tlsCACert == "${chain.pem}"'
check '[select(.kind == "Job" or .kind == "Deployment") | .spec.template.spec.volumes[]? | select(.name == "elasticsearch-ca" and .secret.secretName == "ca" and .secret.items[0].key == "chain.pem")] | length == 2'
check '[select(.kind == "PersistentVolumeClaim" or .metadata.name == "demo-unifabric-elasticsearch")] | length == 0'

manifest=$(render "${sflow[@]}" --set "$es.schema.create=false" --is-upgrade)
check '[select(.kind == "Job")] | length == 0'
check 'select(.kind == "Deployment" and .metadata.name == "demo-unifabric-ebpf-flow-event-collector") | .spec.template.spec | (.initContainers == null and .containers[0].env[0].valueFrom.secretKeyRef.name == "writer")'

rdma=(--set agent.ebpfFlow.enabled=true --set agent.ebpfFlow.flowEvents.enabled=true)
manifest=$(render "${rdma[@]}" "${external[@]}")
check 'select(.kind == "Job") | .spec.template.spec.containers[0].env[] | select(.name == "ES_SCHEMA_CONFIG") | .value | from_json | (.rdma.index == "unifabric-node-ebpf-flow" and .sflow == null)'
check 'select(.kind == "ConfigMap" and .data."config.yaml" != null) | .data."config.yaml" | from_yaml | .exporters.elasticsearch.logs_index == "unifabric-node-ebpf-flow"'
check 'select(.kind == "GrafanaDatasource" and .spec.datasource.uid == "unifabric-elasticsearch") | .spec.datasource.jsonData.index == "unifabric-node-ebpf-flow"'
manifest=$(render "${rdma[@]}" "${sflow[@]}" --set "$es.index=custom-host-flows")
check 'select(.kind == "Job") | .spec.template.spec.containers[0].env[] | select(.name == "ES_SCHEMA_CONFIG") | .value | from_json | (.rdma.index == "custom-host-flows" and .sflow.index == "unifabric-switch-sflow")'
manifest=$(render "${rdma[@]}" "${sflow[@]}")
check 'select(.kind == "Job") | .spec.template.spec.containers[0].env[] | select(.name == "ES_SCHEMA_CONFIG") | .value | from_json | (.rdma.index == "unifabric-node-ebpf-flow" and .sflow.index == "unifabric-switch-sflow")'
manifest=$(render --set sflow.enabled=true --set sflow.otel.endpoint=collector:4317)
check '[select(.kind == "Job" or .metadata.name == "demo-unifabric-ebpf-flow-event-collector")] | length == 0'
manifest=$(render "${rdma[@]}" --set ebpfFlowEventCollector.clickhouse.enabled=true)
check 'select(.kind == "Deployment" and .metadata.name == "demo-unifabric-ebpf-flow-event-collector") | .spec.template.spec.initContainers[0].name == "clickhouse-schema"'

if render --set sflow.enabled=true --set "$es.enabled=true" >/dev/null 2>&1; then
  echo 'Expected an error for missing external endpoints' >&2
  exit 1
fi
if render "${sflow[@]}" --set "$es.endpoints[1]=http://es:9200" >/dev/null 2>&1; then
  echo 'Expected an error for HTTP with a CA Secret' >&2
  exit 1
fi
