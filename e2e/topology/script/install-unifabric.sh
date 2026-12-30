#!/usr/bin/env bash

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../../.." && pwd)"

CONTROLLER_REGISTRY="${CONTROLLER_REGISTRY:-}"
CONTROLLER_REPOSITORY="${CONTROLLER_REPOSITORY:-}"
CONTROLLER_TAG="${CONTROLLER_TAG:-}"
AGENT_REGISTRY="${AGENT_REGISTRY:-}"
AGENT_REPOSITORY="${AGENT_REPOSITORY:-}"
AGENT_TAG="${AGENT_TAG:-}"
SFLOW_REGISTRY="${SFLOW_REGISTRY:-}"
SFLOW_REPOSITORY="${SFLOW_REPOSITORY:-}"
SFLOW_TAG="${SFLOW_TAG:-}"
SFLOW_NODE_PORT="${SFLOW_NODE_PORT:-30936}"
CHART_PATH_INPUT="${CHART_PATH:-chart}"
SWITCH_MTLS_MODE="${SWITCH_MTLS_MODE:-auto}"
SCALEOUT_MODE="${SCALEOUT_MODE:-unifabric-roce}"

HELM_TIMEOUT="15m"
ROLLOUT_ID="${ROLLOUT_ID:-$(date -u +%Y%m%d%H%M%S)}"

usage() {
  cat <<'EOF'
Usage:
  e2e/topology/script/install-unifabric.sh

Required image inputs:
  CONTROLLER_REGISTRY   Controller image registry.
  CONTROLLER_REPOSITORY Controller image repository.
  CONTROLLER_TAG        Controller image tag.
  AGENT_REGISTRY        Agent and LLDP image registry.
  AGENT_REPOSITORY      Agent and LLDP image repository.
  AGENT_TAG             Agent and LLDP image tag.
  SFLOW_REGISTRY        sFlow collector image registry.
  SFLOW_REPOSITORY      sFlow collector image repository.
  SFLOW_TAG             sFlow collector image tag.

Optional environment variables:
  CHART_PATH                    Helm chart path. Default: chart
  SWITCH_MTLS_MODE              switchSubscription.mtls.mode. Default: auto
  SCALEOUT_MODE                 topoDiscovery.scaleOut.mode. Default: unifabric-roce
  LOAD_IMAGES_FROM_ARTIFACTS     Use preloaded images without pulling. Default: false
  SFLOW_NODE_PORT               Fixed UDP NodePort for the sFlow Service.
                                Default: 30936
  ROLLOUT_ID                    Pod template rollout marker. Defaults to the
                                current UTC timestamp so each run restarts Pods.

Kubeconfig:
  This script does not accept KUBECONFIG_PATH.
  Use the standard KUBECONFIG environment variable if needed.
EOF
}

if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  usage
  exit 0
fi

if (( $# > 0 )); then
  echo "Unknown argument: ${1}" >&2
  usage >&2
  exit 2
fi

require_command() {
  if ! command -v "${1}" >/dev/null 2>&1; then
    echo "Missing required command: ${1}" >&2
    exit 1
  fi
}

require_non_empty() {
  local name="$1"

  if [[ -z "${!name}" ]]; then
    echo "${name} must not be empty." >&2
    usage >&2
    exit 2
  fi
}

require_node_port() {
  local name="$1"
  local value="${!name}"

  if [[ ! "${value}" =~ ^[0-9]+$ ]]; then
    echo "${name} must be an integer NodePort (got: ${value})" >&2
    exit 2
  fi
  if (( value < 30000 || value > 32767 )); then
    echo "${name} must be within the default Kubernetes NodePort range 30000-32767 (got: ${value})" >&2
    exit 2
  fi
}

resolve_chart_path() {
  if [[ "${CHART_PATH_INPUT}" = /* ]]; then
    CHART_PATH="${CHART_PATH_INPUT}"
  else
    CHART_PATH="${REPO_ROOT}/${CHART_PATH_INPUT}"
  fi
}

require_command helm
require_command kubectl

resolve_chart_path

require_non_empty CONTROLLER_REGISTRY
require_non_empty CONTROLLER_REPOSITORY
require_non_empty CONTROLLER_TAG
require_non_empty AGENT_REGISTRY
require_non_empty AGENT_REPOSITORY
require_non_empty AGENT_TAG
require_non_empty SFLOW_REGISTRY
require_non_empty SFLOW_REPOSITORY
require_non_empty SFLOW_TAG
require_node_port SFLOW_NODE_PORT

case "${SWITCH_MTLS_MODE}" in
  auto|existing|disabled) ;;
  *)
    echo "SWITCH_MTLS_MODE must be auto, existing, or disabled." >&2
    exit 2
    ;;
esac

case "${SCALEOUT_MODE}" in
  unifabric-roce|external) ;;
  *)
    echo "SCALEOUT_MODE must be unifabric-roce or external." >&2
    exit 2
    ;;
esac

if [[ ! -d "${CHART_PATH}" ]]; then
  echo "Helm chart path not found: ${CHART_PATH}" >&2
  exit 2
fi

# The schema hook connects to an external cluster before Helm installs the release.
kubectl create namespace unifabric-system --dry-run=client -o yaml | kubectl apply -f -
if [[ -z "$(kubectl -n unifabric-system get secret e2e-elasticsearch --ignore-not-found -o name)" ]]; then
  openssl rand -hex 24 | tr -d '\n' | kubectl -n unifabric-system create secret generic e2e-elasticsearch --from-file=password=/dev/stdin
fi
kubectl -n unifabric-system apply -f "${SCRIPT_DIR}/elasticsearch.yaml"
kubectl -n unifabric-system rollout status deployment/e2e-elasticsearch --timeout=5m

HELM_ARGS=(
  upgrade --install unifabric "${CHART_PATH}"
  --namespace unifabric-system
  --create-namespace
  --wait
  --timeout "${HELM_TIMEOUT}"
  --debug

  --set-string fabricNode.scaleOutInterfaceSelector="interface=eth1\\,eth2\\,eth3\\,eth4\\,eth5\\,eth6\\,eth7\\,eth8"
  --set-string fabricNode.storageInterfaceSelector=interface=eth9

  --set-string controller.image.registry="${CONTROLLER_REGISTRY}"
  --set-string controller.image.repository="${CONTROLLER_REPOSITORY}"
  --set-string controller.image.tag="${CONTROLLER_TAG}"
  --set-string controller.image.pullPolicy=Always
  --set-string "controller.podAnnotations.e2e\\.unifabric\\.io/rollout=${ROLLOUT_ID}"

  --set-string agent.image.registry="${AGENT_REGISTRY}"
  --set-string agent.image.repository="${AGENT_REPOSITORY}"
  --set-string agent.image.tag="${AGENT_TAG}"
  --set-string agent.image.pullPolicy=Always
  --set-string "agent.podAnnotations.e2e\\.unifabric\\.io/rollout=${ROLLOUT_ID}"

  --set-string topoDiscovery.scaleUp.mode=external
  --set-string topoDiscovery.scaleOut.mode="${SCALEOUT_MODE}"
  --set-string topoDiscovery.storage.mode=unifabric-roce

  --set sflow.enabled=true
  --set-string sflow.image.registry="${SFLOW_REGISTRY}"
  --set-string sflow.image.repository="${SFLOW_REPOSITORY}"
  --set-string sflow.image.tag="${SFLOW_TAG}"
  --set-string sflow.image.pullPolicy=Always
  --set-string "sflow.podAnnotations.e2e\\.unifabric\\.io/rollout=${ROLLOUT_ID}"
  --set-string sflow.service.type=NodePort
  --set sflow.service.nodePort="${SFLOW_NODE_PORT}"
  --set ebpfFlowEventCollector.elasticsearch.enabled=true
  --set-string 'ebpfFlowEventCollector.elasticsearch.endpoints[0]=http://e2e-elasticsearch:9200'
  --set-string ebpfFlowEventCollector.elasticsearch.existingSecret=e2e-elasticsearch
  --set grafanaDashboard.enabled=true
  --set-string grafanaDashboard.kind=GrafanaDashboard

  --set-string switchSubscription.mtls.mode="${SWITCH_MTLS_MODE}"

)

if [[ "${LOAD_IMAGES_FROM_ARTIFACTS:-false}" == "true" ]]; then
  HELM_ARGS+=(
    --set-string controller.image.pullPolicy=Never
    --set-string agent.image.pullPolicy=Never
    --set-string sflow.image.pullPolicy=Never
  )
fi

printf '%q' helm
printf ' %q' "${HELM_ARGS[@]}"
printf '\n'
helm "${HELM_ARGS[@]}"
