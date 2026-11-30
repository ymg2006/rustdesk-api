// Real browser + backend integration. Never reads the deployment configuration/database.
// Requires Go, Node 22+, a Chromium browser and the sibling rustdesk-api-web dependencies.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const os = require('node:os')
const crypto = require('node:crypto')
const net = require('node:net')
const { spawn, execFileSync } = require('node:child_process')
const { once } = require('node:events')
const { setTimeout: delay } = require('node:timers/promises')

const root = path.resolve(__dirname, '..')
const web = path.resolve(root, '..', 'rustdesk-api-web')
const artifacts = path.join(root, '.extra', 'e2e')
fs.mkdirSync(artifacts, { recursive: true })
const run = fs.mkdtempSync(path.join(artifacts, 'run-'))
const report = { checks: [], errors: [], limitations: ['Isolated SQLite and file cache; PostgreSQL and Redis are not exercised.', 'No hbbs/hbbr command server or physical remote desktop; unavailable command state is checked.', 'No external payment, SMTP or OIDC provider credentials are used.'], run, started: new Date().toISOString() }
const browser = process.env.CHROME_PATH || [
  'C:/Program Files (x86)/Microsoft/Edge/Application/msedge.exe',
  'C:/Program Files/Google/Chrome/Application/chrome.exe',
].find(p => fs.existsSync(p))
const env = Object.fromEntries(Object.entries(process.env).filter(([k]) => !/^RUSTDESK_API_/i.test(k)))
let backend, edge, socket, send, evaluate, password, origin, backendOutput = ''
const exceptions = [], responses = [], requests = new Map(), pendingBodies = new Set()
const labels = JSON.parse(fs.readFileSync(path.join(web, 'src/utils/i18n/en.json')))
const t = key => labels[key]?.One || key
let phase = 'startup'
let navigation = 0

function pass(name) { report.checks.push(name); console.log('PASS ' + name) }
function command(exe, args, cwd, log) {
  try { fs.writeFileSync(path.join(run, log), execFileSync(exe, args, { cwd, env, windowsHide: true, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] })) }
  catch (error) { fs.writeFileSync(path.join(run, log), (error.stdout || '') + (error.stderr || '')); throw error }
}
function files(directory) {
  return fs.readdirSync(directory, {withFileTypes:true}).flatMap(e => e.isDirectory() ? files(path.join(directory,e.name)) : [path.join(directory,e.name)])
}
function sourceHash() {
  const hash = crypto.createHash('sha256')
  for (const file of [...files(path.join(web,'src')), ...files(path.join(web,'public')), ...['index.html','vite.config.js','package.json','.env.production'].map(p=>path.join(web,p))].sort()) {
    hash.update(path.relative(web,file)); hash.update(fs.readFileSync(file))
  }
  return hash.digest('hex')
}
async function until(fn, description, ms = 20000) {
  const end = Date.now() + ms
  while (Date.now() < end) { const result = await fn(); if (result) return result; await delay(100) }
  throw new Error('Timed out: ' + description)
}
async function stopBackend() {
  if (!backend || backend.exitCode !== null) return
  const done = once(backend, 'exit')
  backend.kill()
  await done
}
async function startBackend() {
  backend = spawn(path.join(run, 'api.exe'), ['-c', path.join(run, 'config.yaml')], { cwd: run, env, windowsHide: true, stdio: ['ignore', 'pipe', 'pipe'] })
  for (const stream of [backend.stdout, backend.stderr]) stream.on('data', chunk => {
    backendOutput += chunk.toString()
    const match = backendOutput.match(/Generated initial admin password:\s*(\S+)/)
    if (match) password = match[1]
  })
  await until(async () => {
    assert.equal(backend.exitCode, null, 'Backend exited: ' + backendOutput.replace(/Generated initial admin password: \S+/g, 'Generated initial admin password: [REDACTED]').slice(-2500))
    try { return (await fetch(origin + '/api/admin/login-options')).ok } catch { return false }
  }, 'backend startup', 45000)
}
async function screenshot(name) {
  const result = await send('Page.captureScreenshot', { format: 'png' })
  fs.writeFileSync(path.join(run, name + '.png'), Buffer.from(result.data, 'base64'))
}
async function body() { return evaluate("document.body.innerText") }
async function navigate(route, expected = '') {
  phase = route
  await send('Page.navigate', { url: origin + '/_admin/?e2e=' + (++navigation) + '#' + route })
  await until(async () => {
    try { return await evaluate(`!!document.querySelector('main') && document.querySelector('main').innerText.includes(${JSON.stringify(expected)}) && location.hash === ${JSON.stringify('#' + (route === '/membership' ? '/adminSubscriptions' : route))}`) } catch { return false }
  }, 'render ' + route)
  await delay(450)
  assert.equal(await evaluate('location.hash'), '#' + (route === '/membership' ? '/adminSubscriptions' : route))
  if (route === '/serverCmd') {
    assert.ok((await body()).includes(t('NotAvailable')), 'Missing hbbs/hbbr must be shown as unavailable')
    pass('Command page honestly reports unavailable isolated hbbs/hbbr')
  } else {
    assert.equal(await evaluate("document.querySelectorAll('.el-message--error').length"), 0, 'API error on ' + route + ': ' + (await body()).slice(-900))
  }
}
async function fill(selector, value) {
  assert.ok(await evaluate(`(() => { const e=document.querySelector(${JSON.stringify(selector)}); if(!e)return false; Object.getOwnPropertyDescriptor(e.tagName==='TEXTAREA'?HTMLTextAreaElement.prototype:HTMLInputElement.prototype,'value').set.call(e,${JSON.stringify(value)}); e.dispatchEvent(new Event('input',{bubbles:true})); e.dispatchEvent(new Event('change',{bubbles:true})); return true })()`), 'Missing field: ' + selector)
}
async function field(label, value, scope = 'body') {
  const selector = await evaluate(`(() => { const scope=document.querySelector(${JSON.stringify(scope)}); const item=[...scope.querySelectorAll('.el-form-item')].find(e=>e.querySelector('label')?.innerText.replace(/\\s*[*:]\\s*/g,'').trim()===${JSON.stringify(label)}); const input=item?.querySelector('input:not([readonly]),textarea'); if(!input)return null; input.setAttribute('data-e2e-field','target'); return '[data-e2e-field="target"]' })()`)
  assert.ok(selector, 'Missing label ' + label + ': ' + (await body()).slice(-1200))
  await fill(selector, value)
  await evaluate("document.querySelector('[data-e2e-field]')?.removeAttribute('data-e2e-field')")
}
async function click(text, scope = 'body') {
  assert.ok(await evaluate(`(() => {const e=[...document.querySelector(${JSON.stringify(scope)}).querySelectorAll('button')].find(e=>e.innerText.trim()===${JSON.stringify(text)} && e.getBoundingClientRect().width && !e.disabled); if(!e)return false; e.click();return true})()`), 'Missing button ' + text + ': ' + (await body()).slice(-1000))
}
async function openSelect(label) {
  assert.ok(await evaluate(`(() => {const item=[...document.querySelectorAll('.form-card .el-form-item')].find(e=>e.querySelector('label')?.innerText.trim()===${JSON.stringify(label)});const e=item?.querySelector('.el-select__wrapper');if(!e)return false;e.click();return true})()`), 'Missing select ' + label)
}
async function api(route, data) {
  return evaluate(`fetch(${JSON.stringify('/api/admin' + route)}, {method:${JSON.stringify(data === undefined ? 'GET' : 'POST')}, headers:{'Content-Type':'application/json','Accept-Language':'en'},${data === undefined ? '' : 'body:JSON.stringify(' + JSON.stringify(data) + '),'} credentials:'same-origin'}).then(r=>r.json())`)
}
async function login(username, secret) {
  phase = 'login'
  await send('Page.navigate', { url: origin + '/_admin/#/login' })
  await until(() => evaluate("!!document.querySelector('.login-form input')"), 'login form')
  await field('Username', username)
  await field('Password', secret)
  await click('Login')
  await until(() => evaluate("!!document.querySelector('main')"), 'successful browser login')
}
function totp(secret) {
  let bits = ''
  for (const c of secret.toUpperCase().replace(/=+$/, '')) bits += 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'.indexOf(c).toString(2).padStart(5, '0')
  const key = Buffer.from(bits.match(/.{8}/g).map(b => parseInt(b, 2)))
  const counter = Buffer.alloc(8)
  counter.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 30000)))
  const digest = crypto.createHmac('sha1', key).update(counter).digest()
  return String((digest.readUInt32BE(digest[19] & 15) & 0x7fffffff) % 1000000).padStart(6, '0')
}
async function logout() {
  phase = 'logout'
  assert.equal((await api('/logout', {})).code, 0)
  phase = 'negative'
  assert.equal((await api('/user/current')).code, 401)
  pass('Logout revokes the real browser session')
}

async function main() {
  assert.ok(browser, 'Set CHROME_PATH to a Chromium browser')
  report.backendHead = execFileSync('git', ['rev-parse', 'HEAD'], { cwd: root, encoding: 'utf8' }).trim()
  report.frontendHead = execFileSync('git', ['rev-parse', 'HEAD'], { cwd: web, encoding: 'utf8' }).trim()
  report.frontendSourceHash = sourceHash()
  fs.mkdirSync(path.join(run, 'data'))
  fs.mkdirSync(path.join(run, 'runtime'))
  for (const folder of ['templates', 'i18n']) fs.cpSync(path.join(root, 'resources', folder), path.join(run, 'resources', folder), { recursive: true })
  command('go', ['build', '-o', path.join(run, 'api.exe'), './cmd/apimain.go'], root, 'backend-build.log')
  command(process.execPath, [path.join(web, 'node_modules/vite/bin/vite.js'), 'build', '--outDir', path.join(run, 'resources/admin')], web, 'frontend-build.log')
  assert.equal(sourceHash(), report.frontendSourceHash, 'Frontend changed during build; rerun against stable source')
  if (process.argv.includes('--packaged-web')) {
    const built = path.join(run,'resources/admin'), packaged = path.join(root,'resources/admin')
    const builtFiles = files(built).map(f=>path.relative(built,f)).sort()
    assert.deepEqual(files(packaged).map(f=>path.relative(packaged,f)).sort(), builtFiles, 'Packaged frontend file inventory')
    for (const file of builtFiles) assert.ok(fs.readFileSync(path.join(built,file)).equals(fs.readFileSync(path.join(packaged,file))), 'Packaged frontend differs: ' + file)
    pass('Packaged frontend matches fresh production build byte for byte')
  }
  pass('Fresh backend and production frontend builds')
  const listener = net.createServer().listen(0, '127.0.0.1')
  await once(listener, 'listening')
  const port = listener.address().port
  await new Promise(resolve => listener.close(resolve))
  origin = `http://127.0.0.1:${port}`
  fs.writeFileSync(path.join(run, 'config.yaml'), `lang: en\napp:\n  web-client: 0\n  register: false\n  captcha-threshold: -1\n  token-expire: 2h\nadmin:\n  title: RustDesk E2E\n  relay-stats-host: 127.0.0.1\n  id-server-port: 39116\n  relay-server-port: 39117\ngin:\n  api-addr: "127.0.0.1:${port}"\n  mode: release\n  resources-path: ./resources\n  trust-proxy: 127.0.0.1\ngorm:\n  type: sqlite\ncache:\n  type: file\n  file-dir: ./runtime/cache\njwt:\n  key: ${crypto.randomBytes(32).toString('hex')}\n  expire-duration: 2h\nrustdesk:\n  id-server: 127.0.0.1:39116\n  relay-server: 127.0.0.1:39117\n  api-server: "${origin}"\n  key: e2e-public-key\n  personal: 1\nlogger:\n  path: ./runtime/e2e.log\n  level: info\n`)
  await startBackend()
  assert.ok(password, 'Initial isolated administrator password generated')
  const denied = await (await fetch(origin + '/api/admin/user/current')).json()
  assert.equal(denied.code, 401)
  pass('Real server starts and rejects anonymous protected API access')
  const profile = path.join(run, 'browser-profile')
  edge = spawn(browser, ['--headless=new', '--disable-gpu', '--disable-extensions', '--disable-background-networking', '--no-first-run', '--no-default-browser-check', '--remote-debugging-port=0', `--user-data-dir=${profile}`, 'about:blank'], { windowsHide: true, stdio: 'ignore' })
  await until(() => fs.existsSync(path.join(profile, 'DevToolsActivePort')), 'browser startup')
  const browserPort = fs.readFileSync(path.join(profile, 'DevToolsActivePort'), 'utf8').split('\n')[0]
  const targets = await (await fetch(`http://127.0.0.1:${browserPort}/json/list`)).json()
  socket = new WebSocket(targets.find(t => t.type === 'page').webSocketDebuggerUrl)
  await once(socket, 'open')
  let id = 0
  const pending = new Map()
  send = (method, params = {}) => new Promise((resolve, reject) => {
    const requestId = ++id
    const timer = setTimeout(() => { pending.delete(requestId); reject(new Error('CDP timeout: ' + method)) }, 20000)
    pending.set(requestId, { resolve, reject, timer })
    socket.send(JSON.stringify({ id: requestId, method, params }))
  })
  socket.addEventListener('message', event => {
    const m = JSON.parse(event.data)
    if (m.id) { const p = pending.get(m.id); if (!p) return; pending.delete(m.id); clearTimeout(p.timer); m.error ? p.reject(new Error(JSON.stringify(m.error))) : p.resolve(m.result) }
    if (m.method === 'Runtime.exceptionThrown') exceptions.push({ phase, error: m.params.exceptionDetails.exception?.description || m.params.exceptionDetails.text })
    if (m.method === 'Network.responseReceived' && m.params.response.url.startsWith(origin) && !m.params.response.url.startsWith(origin + '/api/') && m.params.response.status >= 400) report.errors.push('HTTP ' + m.params.response.status + ': ' + m.params.response.url)
    if (m.method === 'Network.responseReceived' && m.params.response.url.startsWith(origin + '/api/')) requests.set(m.params.requestId, { phase, url: new URL(m.params.response.url).pathname, status: m.params.response.status })
    if (m.method === 'Network.loadingFinished' && requests.has(m.params.requestId)) {
      const request = requests.get(m.params.requestId)
      requests.delete(m.params.requestId)
      const task = send('Network.getResponseBody', { requestId: m.params.requestId }).then(result => {
        try { const json = JSON.parse(result.body); responses.push({ ...request, code: json.code, message: json.message }) } catch { responses.push(request) }
      }).catch(() => {}).finally(() => pendingBodies.delete(task))
      pendingBodies.add(task)
    }
  })
  evaluate = async expression => {
    const r = await send('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })
    assert.equal(r.exceptionDetails, undefined, r.exceptionDetails?.exception?.description)
    return r.result.value
  }
  await send('Runtime.enable')
  await send('Page.enable')
  await send('Network.enable')
  await send('Page.addScriptToEvaluateOnNewDocument', { source: "localStorage.setItem('lang','en')" })
  await send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false })
  await login('admin', password)
  assert.equal((await api('/user/current')).data.username, 'admin')
  pass('Administrator logs in through the real browser and receives a working session')
  const pages = [
    ['/user/index', 'Username'], ['/device/peer', 'Offline'], ['/audit/conn', 'Attempts'], ['/audit/file', 'From'],
    ['/audit/directOk', ''], ['/audit/accountOp', 'Operator'], ['/audit/addressBookOp', 'Operator'],
    ['/cluster', ''], ['/retention', 'Retention'], ['/system/strategy', 'Force all clients'],
    ['/versionRelease', 'Version'], ['/configFile', 'yaml'], ['/user/add', 'Initial password'],
    ['/membership', ''], ['/serverStatus', ''], ['/my/info', t('MfaSetup')],
    ['/home', ''], ['/my/peer', ''], ['/my/address_book_collection', ''], ['/my/address_book', ''],
    ['/my/tag', ''], ['/my/shareRecord', ''], ['/my/loginLog', ''], ['/my/subscription', ''],
    ['/device/deviceGroup', ''], ['/user/group', ''], ['/userToken', ''], ['/oauth', ''],
    ['/ab/collection', ''], ['/ab/addressBook', ''], ['/ab/tag', ''],
    ['/serverCmd', ''], ['/alertConfig', ''], ['/stationMessages', ''],
    ['/processMonitor', ''], ['/shareRecord', ''], ['/inviteCodes', ''], ['/loginLog', ''],
  ]
  for (const width of process.argv.includes('--workflows-only') ? [] : [1440, 390]) {
    await send('Emulation.setDeviceMetricsOverride', { width, height: 900, deviceScaleFactor: 1, mobile: width < 500 })
    for (const [route, expected] of pages) { await navigate(route, expected); pass(`${width}px live page ${route}`) }
    await screenshot('pages-' + width)
  }
  await send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false })
  // Substantive browser mutations are below; every request reaches the real server.
  await workflows()
  assert.equal(sourceHash(), report.frontendSourceHash, 'Frontend source changed during E2E; rerun')
  await Promise.allSettled([...pendingBodies])
  assert.deepEqual(exceptions, [], 'Browser runtime exceptions')
  const expectedUnavailable = r => r.phase === '/serverCmd' && r.url === '/api/admin/rustdesk/sendCmd' && r.code === 101 && /^dial tcp 127\.0\.0\.1:3911[57]:/.test(r.message)
  const failures = responses.filter(r => r.phase !== 'negative' && !(r.phase === 'mfa challenge' && r.code === 113) && !expectedUnavailable(r) && (r.status >= 400 || (r.code !== undefined && r.code !== 0)))
  assert.deepEqual(failures, [], 'Unexpected real API failures')
  assert.deepEqual(report.errors, [], 'Unexpected resource failures')
  pass('No unexpected API failures or browser exceptions')
}

async function workflows() {
  // Create a release using the actual Vue form, and verify public client visibility.
  await navigate('/versionRelease', 'Version')
  const latest = () => fetch(origin + '/api/version/latest?platform=windows').then(r => r.json())
  assert.equal((await latest()).data.version, '') // prime the real cache before mutations
  await field('Version', '9.9.9-e2e')
  await field(t('DownloadUrl'), 'https://example.invalid/e2e.exe')
  await field(t('ReleaseNotes'), 'Live browser integration release')
  assert.ok(await evaluate("(() => {const e=document.querySelector('.list-query .el-switch');if(!e)return false;e.click();return true})()"))
  await click(t('Publish'))
  await until(async () => (await latest()).data.version === '9.9.9-e2e', 'published release visible to clients')
  assert.equal((await latest()).data.force_update, true)
  await until(() => evaluate("!!document.querySelector('.el-table__body-wrapper tbody tr')"), 'release row')
  await click(t('Edit'), '.el-table__body-wrapper tbody tr')
  await field(t('DownloadUrl'), '')
  await field(t('ReleaseNotes'), '')
  await evaluate("document.querySelector('.list-query .el-switch').click()")
  await click(t('Save'))
  await until(async () => { const r = (await latest()).data; return r.url === '' && r.note === '' && r.force_update === false }, 'clear release fields and invalidate client cache')
  pass('Release publish and edit through browser; public client sees cleared fields and updated cache')
  await click(t('Disable'), '.el-table__body-wrapper tbody tr')
  await until(async () => (await latest()).data.version === '', 'release disable')
  await click(t('Enable'), '.el-table__body-wrapper tbody tr')
  await until(async () => (await latest()).data.version === '9.9.9-e2e', 'release enable')
  pass('Release enable/disable updates public client API immediately')

  await navigate('/retention', 'Retention')
  await fill('.el-input-number input', '45')
  await evaluate("document.querySelectorAll('.el-input-number input')[1].setAttribute('data-e2e-audit','true')")
  await fill('[data-e2e-audit]', '120')
  await click(t('Save'))
  await until(async () => {const r=(await api('/retention/info')).data;return r.log_max_days===45 && r.audit_retention_days===120}, 'retention settings saved')
  pass('Retention settings saved through the browser and read back from backend')
  await navigate('/cluster', t('NodeSaveWeights'))
  await field(t('NodeSessions'), '0.45', 'main')
  await click(t('NodeSaveWeights'), 'main')
  await until(async () => (await api('/node/score-config')).data.weights.sessions === 0.45, 'cluster scheduling weight saved')
  const cluster = (await api('/node/list')).data
  assert.equal(cluster.weights.sessions, 0.45)
  assert.equal(cluster.offlineSec, 60)
  pass('Cluster weights save through browser and agree across real node APIs')

  // Creating users, changing roles, and status toggles exercises the retained fork contracts.
  await navigate('/user/index', 'Username')
  await navigate('/user/add', t('InitialPassword'))
  const userPassword = 'E2e!' + crypto.randomBytes(8).toString('hex')
  await field('Username', 'e2e-user')
  await field('Email', 'e2e@example.invalid')
  await field('Nickname', 'Live E2E User')
  await field(t('InitialPassword'), userPassword)
  await openSelect(t('Group'))
  await until(() => evaluate("[...document.querySelectorAll('.el-tree-node__content')].some(e=>e.getBoundingClientRect().width)"), 'group options')
  await evaluate("[...document.querySelectorAll('.el-tree-node__content')].find(e=>e.getBoundingClientRect().width).click()")
  await evaluate("document.querySelector('.form-card .el-switch').click()")
  await click('1 Month')
  const expiry = Math.floor(Number(await evaluate("document.querySelector('.el-date-editor input').value ? Date.now()+30*86400000 : 0")) / 1000)
  await click(t('Submit'))
  const user = await until(async () => (await api('/user/list?page=1&page_size=100')).data?.list?.find(u => u.username === 'e2e-user'), 'browser user creation')
  assert.equal(user.role, 'user')
  assert.equal(user.status, 1)
  assert.ok(Math.abs(user.expired_at - expiry) < 120, 'New user expiration must persist: ' + JSON.stringify({ actual: user.expired_at, expected: expiry }))
  pass('User created through browser with initial password, group, enabled status and expiry')
  await logout()
  await login('e2e-user', userPassword)
  await navigate('/my/info', t('MfaSetup'))
  phase = 'negative'
  for (const route of ['/config/file/get', '/retention/info', '/node/list', '/version/list']) assert.equal((await api(route)).code, 403, 'Regular user must not access ' + route)
  pass('Created regular user can log in; administrative APIs reject their real session')
  await navigate('/my/address_book_collection', t('Add'))
  await click(t('Add'), 'main')
  await until(() => evaluate("!!document.querySelector('.el-dialog input')"), 'personal address book dialog')
  await field(t('Name'), 'E2E Address Book', '.el-dialog')
  await click(t('Submit'), '.el-dialog')
  await until(async () => (await api('/my/address_book_collection/list?page=1&page_size=100')).data?.list?.some(c=>c.name==='E2E Address Book'), 'address book saved')
  await send('Page.reload')
  await until(() => evaluate("document.querySelector('main')?.innerText.includes('E2E Address Book')"), 'address book after browser reload')
  pass('Regular user creates an address book through browser and reloads persisted data')
  // Use the real RustDesk HTTP client protocol; this is not a physical remote-desktop session.
  const clientRequest = async (route, data, token) => {
    const r = await fetch(origin + '/api' + route, {method: data === undefined ? 'GET' : 'POST', headers: {'Content-Type':'application/json', ...(token ? {Authorization:'Bearer '+token} : {})}, ...(data === undefined ? {} : {body:JSON.stringify(data)})})
    const text = await r.text()
    let result; try { result=JSON.parse(text) } catch { result=text }
    assert.ok(r.ok, 'Client API HTTP ' + r.status + ': ' + route)
    assert.equal(result?.error, undefined, 'Client API business error: ' + JSON.stringify(result))
    return result
  }
  const client = await clientRequest('/login', {username:'e2e-user',password:userPassword,id:'987654321',uuid:'e2e-device-uuid',deviceInfo:{name:'E2E Workstation',os:'Windows',type:'client'}})
  assert.ok(client.access_token)
  assert.equal((await clientRequest('/user/info', undefined, client.access_token)).name, 'e2e-user')
  assert.equal(await clientRequest('/sysinfo', {id:'987654321',uuid:'e2e-device-uuid',hostname:'E2E Workstation',os:'Windows',cpu:'Test CPU',memory:'8 GB',version:'9.9.9-e2e',username:'e2e-user'}), 'SYSINFO_UPDATED')
  await navigate('/my/peer', '')
  await until(() => evaluate("document.querySelector('main')?.innerText.includes('E2E Workstation')"), 'client device visible to owner')
  pass('Real RustDesk API login and system report appear in the owner browser device list')
  await logout()
  await login('admin', password)
  await navigate('/user/edit/' + user.id, 'Username')
  await field('Nickname', 'Edited E2E User')
  await openSelect(t('Role'))
  await until(() => evaluate("[...document.querySelectorAll('.el-select-dropdown__item')].some(e=>e.innerText.trim()==='Administrator' && e.getBoundingClientRect().width)"), 'role options')
  await evaluate("[...document.querySelectorAll('.el-select-dropdown__item')].find(e=>e.innerText.trim()==='Administrator' && e.getBoundingClientRect().width).click()")
  await field(t('SuperAdminUsername'), 'admin')
  await field(t('SuperAdminPassword'), password)
  await click(t('Submit'))
  await until(async () => (await api('/user/detail/' + user.id)).data.role === 'admin', 'confirmed role promotion')
  await navigate('/user/index', 'Username')
  const row = `([...document.querySelectorAll('.el-table__body-wrapper tbody tr')].find(e=>e.innerText.includes('e2e-user')))`
  await evaluate(`${row}.querySelector('.el-switch').click()`)
  await until(async () => (await api('/user/detail/' + user.id)).data.status === 2, 'disable promoted administrator')
  let edited = (await api('/user/detail/' + user.id)).data
  assert.equal(edited.role, 'admin')
  assert.equal(edited.nickname, 'Edited E2E User')
  await evaluate(`${row}.querySelector('.el-switch').click()`)
  await until(async () => (await api('/user/detail/' + user.id)).data.status === 1, 're-enable promoted administrator')
  pass('Confirmed role promotion and status toggles preserve administrator role and user profile')

  // Configuration writes require a second, real super-administrator credential check.
  await navigate('/configFile', 'yaml')
  const config = await evaluate("document.querySelector('textarea').value")
  assert.ok(config.includes('RustDesk E2E'))
  phase = 'negative'
  assert.notEqual((await api('/config/file/update', {content:config.replace('RustDesk E2E','Unauthorized'),verify_username:'admin',verify_password:'invalid-e2e-password'})).code, 0)
  assert.ok(fs.readFileSync(path.join(run,'config.yaml'),'utf8').includes('RustDesk E2E'))
  phase = '/configFile'
  await fill('textarea', config.replace('RustDesk E2E', 'RustDesk E2E Restarted'))
  await click(t('Save'))
  await until(() => evaluate("!!document.querySelector('.el-dialog input')"), 'config authorization dialog')
  await field(t('SuperAdminUsername'), 'admin', '.el-dialog')
  await field(t('SuperAdminPassword'), password, '.el-dialog')
  await click(t('Confirm'), '.el-dialog')
  await until(() => fs.readFileSync(path.join(run, 'config.yaml'), 'utf8').includes('RustDesk E2E Restarted'), 'authorized config saved')
  pass('Config editor writes only the isolated YAML after super-administrator confirmation')

  // Enable TOTP using the secret displayed by the real UI, then sign in again.
  await navigate('/my/info', t('MfaSetup'))
  await click(t('MfaSetup'))
  await until(() => evaluate("!!document.querySelector('.el-dialog input[readonly]')"), 'MFA setup secret')
  const secret = await evaluate("document.querySelector('.el-dialog input[readonly]').value")
  await field(t('MfaCode'), totp(secret), '.el-dialog')
  await click(t('MfaEnable'), '.el-dialog')
  await until(async () => (await api('/user/mfa/status')).data.mfa_enabled === true, 'MFA enabled')
  await until(() => evaluate("[...document.querySelectorAll('.el-dialog')].some(e=>e.innerText.includes('Backup Recovery Codes') && e.getBoundingClientRect().width)"), 'recovery codes')
  const recoveryCodes = await evaluate("[...document.querySelectorAll('.el-dialog li')].map(e=>e.innerText.trim())")
  assert.ok(recoveryCodes.length >= 5)
  // Avoid saving secrets or recovery-code screenshots in the report.
  await logout()
  phase = 'mfa challenge'
  await send('Page.navigate', { url: origin + '/_admin/#/login' })
  await until(() => evaluate("!!document.querySelector('.login-form input[type=password]')"), 'password login')
  await field('Username', 'admin')
  await field('Password', password)
  await click(t('Login'))
  await until(() => evaluate("document.body.innerText.includes('Verify & Login')"), 'MFA challenge')
  await field(t('MfaCode'), totp(secret))
  // Enter key must not submit a native form/reload and lose the challenge.
  await evaluate("document.querySelector('.login-form input').focus()")
  await send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Enter', code: 'Enter', windowsVirtualKeyCode: 13 })
  await send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Enter', code: 'Enter', windowsVirtualKeyCode: 13 })
  await until(() => evaluate("!!document.querySelector('main')"), 'TOTP browser login with Enter')
  pass('MFA enrollment, recovery-code generation and TOTP login using Enter key')

  // Restart the actual process; same SQLite data and file cache, fresh runtime.
  phase = 'restart'
  await stopBackend()
  await startBackend()
  await navigate('/retention', 'Retention')
  const retained = (await api('/retention/info')).data
  assert.equal(retained.log_max_days, 45)
  assert.equal(retained.audit_retention_days, 120)
  assert.equal((await api('/user/detail/' + user.id)).data.role, 'admin')
  assert.equal((await latest()).data.version, '9.9.9-e2e')
  assert.equal((await api('/config/admin')).data.title, 'RustDesk E2E Restarted')
  assert.equal((await api('/user/mfa/status')).data.mfa_enabled, true)
  assert.equal((await api('/node/score-config')).data.weights.sessions, 0.45)
  pass('Real process restart preserves session, users/roles, release, retention, config and MFA')
  await screenshot('restart-persistence')

  await navigate('/versionRelease', 'Version')
  await click(t('Delete'), '.el-table__body-wrapper tbody tr')
  await until(() => evaluate("!!document.querySelector('.el-message-box__btns')"), 'release delete confirmation')
  await click(t('Confirm'), '.el-message-box__btns')
  await until(async () => (await latest()).data.version === '', 'release deleted and cache invalidated')
  pass('Confirmed browser deletion removes release from client update API')
}

main().catch(async error => {
  report.errors.push(error.stack)
  console.error(error.stack)
  if (send && socket?.readyState === WebSocket.OPEN) {
    report.lastPage = await body().catch(() => '')
    await screenshot('failure').catch(() => {})
  }
  process.exitCode = 1
}).finally(async () => {
  if (send && socket?.readyState === WebSocket.OPEN) await send('Browser.close').catch(() => {})
  socket?.close()
  edge?.kill()
  await stopBackend()
  report.responses = responses
  report.exceptions = exceptions
  report.finished = new Date().toISOString()
  fs.writeFileSync(path.join(run, 'backend.log'), backendOutput.replace(/Generated initial admin password:\s*\S+/g, 'Generated initial admin password: [REDACTED]'))
  fs.writeFileSync(path.join(run, 'report.json'), JSON.stringify(report, null, 2))
  fs.writeFileSync(path.join(artifacts, 'latest.json'), JSON.stringify({ run, passed: !report.errors.length, checks: report.checks.length }, null, 2))
  console.log('Artifacts: ' + run)
})
