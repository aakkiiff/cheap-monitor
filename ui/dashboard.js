const ctrSel=document.getElementById('ctr'),tailSel=document.getElementById('tail'),
searchIn=document.getElementById('search'),refreshBtn=document.getElementById('refresh-btn'),
liveBtn=document.getElementById('live-btn'),logsEl=document.getElementById('logs'),
statusEl=document.getElementById('status');
let liveTimer=null,prevLines=[];

function esc(s){return s.replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;')}
function stripAnsi(s){return s.replace(/\x1b\[[0-9;]*[a-zA-Z]/g,'')}

async function loadContainers(){
	try{
		const r=await fetch('/api/containers');
		const list=await r.json();
		list.sort((a,b)=>a.name.localeCompare(b.name));
		list.forEach(c=>{
			const o=document.createElement('option');
			o.value=c.id;
			o.textContent=c.name+' ('+c.state+')';
			ctrSel.appendChild(o);
		});
	}catch(e){statusEl.textContent='Failed to load containers'}
}

async function loadLogs(){
	const id=ctrSel.value;
	if(!id)return;
	statusEl.textContent='Loading...';
	try{
		const r=await fetch('/api/containers/'+id+'/logs?tail='+tailSel.value);
		if(!r.ok)throw new Error('HTTP '+r.status);
		const text=await r.text();
		render(text);
		statusEl.textContent=new Date().toLocaleTimeString();
	}catch(e){
		logsEl.innerHTML='<div class="empty">'+esc(e.message)+'</div>';
		statusEl.textContent='Error';
	}
}

function render(text){
	if(!text){logsEl.innerHTML='<div class="empty">No logs</div>';return}
	const lines=text.split('\n').filter(l=>l);
	const total=lines.length;
	const oldSet=new Set(prevLines);
	prevLines=lines;
	const newCount=oldSet.size?lines.filter(l=>!oldSet.has(l)).length:0;
	statusEl.dataset.total=total;
	statusEl.dataset.time=new Date().toLocaleTimeString();
	statusEl.textContent=statusEl.dataset.time;
	let html='<div class="newest-bar">Latest logs at top &uarr; ('+total+' lines)'+(newCount?' &mdash; '+newCount+' new':'')+'</div>';
	for(let i=total-1;i>=0;i--){
		const line=stripAnsi(lines[i]);
		const ll=line.toLowerCase();
		const cls=ll.includes('error')||ll.includes('fatal')||ll.includes('panic')?'err':
					ll.includes('warn')?'warn':'';
		const rawHtml=esc(line);
		const isNew=oldSet.size>0&&!oldSet.has(lines[i]);
		html+='<div class="row'+(isNew?' flash':'')+'" data-t="'+esc(ll)+'" data-raw="'+rawHtml.replace(/"/g,'&quot;')+'"><span class="ln">'+(i+1)+'</span><span class="lx '+cls+'">'+rawHtml+'</span></div>';
	}
	logsEl.innerHTML=html||'<div class="empty">No logs</div>';
	applyFilter();
}

function applyFilter(){
	const q=searchIn.value;
	if(!q){
		logsEl.querySelectorAll('.row').forEach(el=>{
			el.classList.remove('hidden');
			el.querySelector('.lx').innerHTML=el.dataset.raw;
		});
		statusEl.textContent=statusEl.dataset.time||'';
		return;
	}
	const ql=q.toLowerCase();
	let count=0;
	logsEl.querySelectorAll('.row').forEach(el=>{
		const text=el.dataset.t;
		if(text.includes(ql)){
			count++;
			el.classList.remove('hidden');
			el.querySelector('.lx').innerHTML=highlight(el.dataset.raw,q);
		}else{
			el.classList.add('hidden');
		}
	});
	statusEl.textContent=count+' / '+statusEl.dataset.total+' lines';
}

function highlight(html,q){
	const re=new RegExp('('+q.replace(/[.*+?^${}()|[\]\\]/g,'\\$&')+')','gi');
	return html.replace(re,'<mark>$1</mark>');
}

ctrSel.addEventListener('change',()=>{prevLines=[];loadLogs()});
refreshBtn.addEventListener('click',loadLogs);
searchIn.addEventListener('input',applyFilter);

liveBtn.addEventListener('click',()=>{
	if(liveTimer){
		clearInterval(liveTimer);
		liveTimer=null;
		liveBtn.textContent='Live';
		liveBtn.classList.remove('active');
	}else{
		liveTimer=setInterval(loadLogs,2000);
		liveBtn.textContent='Stop';
		liveBtn.classList.add('active');
		loadLogs();
	}
});

loadContainers();
